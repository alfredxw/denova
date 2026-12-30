package conversationjournal

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type countingProjection struct {
	Count int `json:"count"`
	Sum   int `json:"sum"`
}

func (p *countingProjection) Reset() error                         { *p = countingProjection{}; return nil }
func (p *countingProjection) Restore(d json.RawMessage) error      { return json.Unmarshal(d, p) }
func (p *countingProjection) Checkpoint() (json.RawMessage, error) { return json.Marshal(p) }
func (p *countingProjection) Apply(record Record) error {
	var v struct {
		N int `json:"n"`
	}
	if err := json.Unmarshal(record.Payload, &v); err != nil {
		return err
	}
	if v.N != 0 {
		p.Count++
		p.Sum += v.N
	}
	return nil
}

var testIdentity = Identity{ID: "session-test", Generation: "generation-1"}

func mustOK(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

func writeLegacyJournal(tb testing.TB, path string, values ...int) []byte {
	tb.Helper()
	data := []byte(`{"type":"session","id":"test"}` + "\n")
	for _, v := range values {
		data = append(append(data, rawValue(tb, v)...), '\n')
	}
	mustOK(tb, os.WriteFile(path, data, 0o600))
	return data
}

func rawValue(tb testing.TB, v int) json.RawMessage {
	tb.Helper()
	data, err := json.Marshal(map[string]int{"n": v})
	mustOK(tb, err)
	return data
}

func openCounting(tb testing.TB, path string, opts Options) (*Journal, *countingProjection) {
	tb.Helper()
	proj := &countingProjection{}
	j, err := Open(context.Background(), path, testIdentity, proj, opts)
	mustOK(tb, err)
	return j, proj
}

func appendRaw(tb testing.TB, path, suffix string) {
	tb.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	mustOK(tb, err)
	_, err = f.WriteString(suffix)
	mustOK(tb, errors.Join(err, f.Close()))
}

func largeJournal(tb testing.TB, txs, payloadBytes int) (*Journal, string) {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "session.jsonl")
	writeLegacyJournal(tb, path)
	j, _ := openCounting(tb, path, Options{FlushEvery: 1 << 20})
	chapter := strings.Repeat("章", payloadBytes/3)
	for v := 1; v <= txs; v++ {
		payload, err := json.Marshal(map[string]any{"n": v, "text": chapter})
		mustOK(tb, err)
		_, err = j.Append(context.Background(), Guard{Cursor: j.Head().Cursor}, payload)
		mustOK(tb, err)
	}
	return j, path
}

func TestJournalAppendRestoreAndCAS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	prefix := writeLegacyJournal(t, path, 1, 2)
	j, proj := openCounting(t, path, Options{FlushEvery: 1})
	if proj.Count != 2 || proj.Sum != 3 {
		t.Fatalf("legacy projection = %#v", proj)
	}
	commit, err := j.Append(t.Context(), Guard{Cursor: j.Head().Cursor}, rawValue(t, 3), rawValue(t, 4))
	mustOK(t, err)
	if commit.Head.Cursor != 4 || proj.Count != 4 || proj.Sum != 10 {
		t.Fatalf("commit=%#v projection=%#v", commit, proj)
	}
	after, err := os.ReadFile(path)
	mustOK(t, err)
	if !strings.HasPrefix(string(after), string(prefix)) {
		t.Fatal("append changed canonical legacy prefix")
	}
	mustOK(t, j.Close())

	reopened, restored := openCounting(t, path, Options{})
	if restored.Count != 4 || restored.Sum != 10 {
		t.Fatalf("restored projection = %#v", restored)
	}
	if s := reopened.ReplayStats(); !s.IndexLoaded || s.IndexRebuilt || s.TailRecordsRead != 0 {
		t.Fatalf("reopen stats = %#v", s)
	}
	index, err := os.ReadFile(SidecarPath(path))
	mustOK(t, err)
	if strings.Contains(string(index), `"n":4`) || strings.Contains(string(index), `"n":3`) {
		t.Fatalf("derived index leaked canonical payload: %s", index)
	}
	second, secondProj := openCounting(t, path, Options{})
	defer second.Close()
	stale := second.Head()
	_, err = reopened.Append(t.Context(), Guard{Cursor: reopened.Head().Cursor}, rawValue(t, 7))
	mustOK(t, err)
	mustOK(t, reopened.Close())
	if _, err = second.Append(t.Context(), Guard{Cursor: stale.Cursor}, rawValue(t, 8)); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale append error = %v", err)
	}
	if secondProj.Count != 5 || secondProj.Sum != 17 {
		t.Fatalf("stale handle did not replay canonical tail: %#v", secondProj)
	}
}

func TestJournalRepairsIncompleteTailOnOpenAndLiveAppend(t *testing.T) {
	for _, tc := range []struct {
		name       string
		beforeOpen bool
		torn       string
	}{
		{"before_open", true, `{"n":`},
		{"external_live_append", false, `{"type":"value","n":99`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			writeLegacyJournal(t, path, 1)
			if tc.beforeOpen {
				appendRaw(t, path, tc.torn)
			}
			j, _ := openCounting(t, path, Options{})
			if !tc.beforeOpen {
				appendRaw(t, path, tc.torn)
			}
			_, err := j.Append(t.Context(), Guard{Cursor: j.Head().Cursor}, rawValue(t, 2))
			mustOK(t, err)
			mustOK(t, j.Close())
			if backups, err := filepath.Glob(path + ".incomplete-*"); err != nil || len(backups) != 1 {
				t.Fatalf("tail backups=%v error=%v", backups, err)
			}
			reopened, restored := openCounting(t, path, Options{})
			defer reopened.Close()
			if restored.Count != 2 || restored.Sum != 3 {
				t.Fatalf("repaired projection = %#v", restored)
			}
		})
	}
}

func TestJournalIndexLifecycleAndCorruptionChecks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeLegacyJournal(t, path, 1)
	j, _ := openCounting(t, path, Options{FlushEvery: 1, SparseEvery: 2})
	mustOK(t, j.Close())

	indexPath := SidecarPath(path)
	fixed := time.Unix(1_700_000_000, 0)
	mustOK(t, os.Chtimes(indexPath, fixed, fixed))
	clean, _ := openCounting(t, path, Options{})
	mustOK(t, clean.Close())
	if info, err := os.Stat(indexPath); err != nil || !info.ModTime().Equal(fixed) {
		t.Fatalf("clean close rewrote index: %v", err)
	}

	appendRaw(t, path, "{\"n\":2}\n")
	tail, proj := openCounting(t, path, Options{})
	if s := tail.ReplayStats(); !s.IndexLoaded || s.IndexRebuilt || s.TailRecordsRead != 1 || proj.Sum != 3 {
		t.Fatalf("stale index tail replay stats=%#v projection=%#v", s, proj)
	}
	cp, cpProj := openCounting(t, path, Options{})
	if s := cp.ReplayStats(); !s.IndexLoaded || s.IndexRebuilt || s.TailRecordsRead != 0 || cpProj.Sum != 3 {
		t.Fatalf("checkpointed tail stats=%#v projection=%#v", s, cpProj)
	}
	mustOK(t, cp.Close())
	for v := 3; v <= 8; v++ {
		_, err := tail.Append(t.Context(), Guard{Cursor: tail.Head().Cursor}, rawValue(t, v))
		mustOK(t, err)
	}
	if recs, err := tail.ReadRange(t.Context(), Range{After: 5, Through: 8, Limit: 3}); err != nil || len(recs) != 3 {
		t.Fatalf("range records=%d err=%v", len(recs), err)
	}
	mustOK(t, tail.Close())

	mustOK(t, os.WriteFile(indexPath, []byte("not-json\n"), 0o600))
	rebuilt, rProj := openCounting(t, path, Options{})
	if !rebuilt.ReplayStats().IndexRebuilt || rProj.Count != 8 || rProj.Sum != 36 {
		t.Fatalf("rebuild stats=%#v projection=%#v", rebuilt.ReplayStats(), rProj)
	}
	mustOK(t, rebuilt.Close())

	data, err := os.ReadFile(path)
	mustOK(t, err)
	mustOK(t, os.WriteFile(path, bytes.Replace(data, []byte(`"n":8`), []byte(`"n":9`), 1), 0o600))
	if _, err := Open(t.Context(), path, testIdentity, &countingProjection{}, Options{}); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("checksum corruption error=%v", err)
	}

	path2 := filepath.Join(t.TempDir(), "session2.jsonl")
	writeLegacyJournal(t, path2, 1)
	j2, _ := openCounting(t, path2, Options{})
	mustOK(t, os.WriteFile(path2, []byte("{\"type\":\"session\",\"id\":\"replacement\"}\n"), 0o600))
	if _, err := j2.Append(t.Context(), Guard{Cursor: j2.Head().Cursor}, rawValue(t, 2)); err == nil || !strings.Contains(err.Error(), "incarnation changed") {
		t.Fatalf("incarnation error=%v", err)
	}
}

func TestFormatBackupPrecedesAppendAndSurvivesRetry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	original := writeLegacyJournal(t, path, 1, 2)
	j, _ := openCounting(t, path, Options{})
	backupPath := path + ".pre-resilience-v1.bak"
	mustOK(t, os.Mkdir(backupPath, 0o700))
	if _, err := j.AppendWithBackup(t.Context(), Guard{Cursor: j.Head().Cursor}, "resilience-v1", rawValue(t, 3)); err == nil {
		t.Fatal("append bypassed its required backup")
	}
	if unchanged, err := os.ReadFile(path); err != nil || !bytes.Equal(unchanged, original) {
		t.Fatalf("failed upgrade changed journal: %v", err)
	}
	mustOK(t, os.Remove(backupPath))
	_, err := j.AppendWithBackup(t.Context(), Guard{Cursor: j.Head().Cursor}, "resilience-v1", rawValue(t, 3))
	mustOK(t, err)
	mustOK(t, j.Close())

	j, _ = openCounting(t, path, Options{})
	_, err = j.AppendWithBackup(t.Context(), Guard{Cursor: j.Head().Cursor}, "resilience-v1", rawValue(t, 4))
	mustOK(t, err)
	if backup, err := os.ReadFile(backupPath); err != nil || !bytes.Equal(backup, original) {
		t.Fatalf("format backup replaced original data: %v", err)
	}
	mustOK(t, j.Close())
}

func TestVisitRangeAndPredecessorChainVerification(t *testing.T) {
	j, path := largeJournal(t, 40, 512)
	defer j.Close()
	sel := Range{After: 3, Through: 11, Limit: 4}
	want, err := j.ReadRange(t.Context(), sel)
	mustOK(t, err)
	var got []Record
	mustOK(t, j.VisitRange(t.Context(), sel, func(r Record) error {
		r.Payload = bytes.Clone(r.Payload)
		got = append(got, r)
		return nil
	}))
	if !reflect.DeepEqual(got, want) {
		t.Fatal("streamed range differs from collected range")
	}
	stop := errors.New("stop")
	visits := 0
	if err := j.VisitRange(t.Context(), sel, func(Record) error { visits++; return stop }); !errors.Is(err, stop) || visits != 1 {
		t.Fatalf("visitor failure: visits=%d err=%v", visits, err)
	}
	mustOK(t, j.Close())

	reopened, _ := openCounting(t, path, Options{SparseEvery: 1024, RecentRecords: 1})
	if recs, err := reopened.ReadRange(t.Context(), Range{After: 29, Through: 30}); err != nil || len(recs) != 1 || recs[0].Location.Cursor != 30 {
		t.Fatalf("range recs=%#v err=%v", recs, err)
	}
	mustOK(t, reopened.Close())

	data, err := os.ReadFile(path)
	mustOK(t, err)
	mustOK(t, os.WriteFile(path, bytes.Replace(data, []byte(`"n":29,`), []byte(`"n":92,`), 1), 0o600))
	reopened2, _ := openCounting(t, path, Options{SparseEvery: 1024, RecentRecords: 1})
	defer reopened2.Close()
	if _, err := reopened2.ReadRange(t.Context(), Range{After: 29, Through: 30}); err == nil {
		t.Fatal("corrupt predecessor was accepted")
	}
}

func TestCodecAndSkipOrHashLine(t *testing.T) {
	id := Identity{ID: "session-codec", Generation: "gen-1"}
	encoded, err := encodeTransaction(id, 7, "abc123", []json.RawMessage{json.RawMessage(`{"kind":"msg","text":"hello ` + transactionKind + `"}`)})
	mustOK(t, err)
	var dec transaction
	mustOK(t, json.Unmarshal(encoded, &dec))
	bodyJSON, err := json.Marshal(dec.transactionBody)
	mustOK(t, err)
	sum := sha256.Sum256(bodyJSON)
	want, err := json.Marshal(transaction{transactionBody: dec.transactionBody, Checksum: hex.EncodeToString(sum[:])})
	mustOK(t, err)
	if !bytes.Equal(encoded, want) {
		t.Fatalf("encoded differs:\ngot:  %s\nwant: %s", encoded, want)
	}
	if body, common, err := decodeTransaction(encoded); err != nil || !common || body.Cursor != 7 {
		t.Fatalf("canonical decode: body=%+v common=%v err=%v", body, common, err)
	}
	var indented bytes.Buffer
	mustOK(t, json.Indent(&indented, encoded, "", "  "))
	if body, common, err := decodeTransaction(indented.Bytes()); err != nil || !common || body.Cursor != 7 {
		t.Fatalf("indented decode: body=%+v common=%v err=%v", body, common, err)
	}
	if _, common, err := decodeTransaction([]byte(`{"version":"legacy-text","note":"mentions ` + transactionKind + `"}`)); err != nil || common {
		t.Fatalf("legacy decode: common=%v err=%v", common, err)
	}
	if recs, isTx, sumOK, err := UnwrapTransactionLine(encoded); err != nil || !isTx || !sumOK || len(recs) != 1 {
		t.Fatalf("UnwrapTransactionLine valid tx: isTx=%v sumOK=%v len=%d err=%v", isTx, sumOK, len(recs), err)
	}
	tampered := bytes.Replace(encoded, []byte("hello"), []byte("HELLO"), 1)
	if recs, isTx, sumOK, err := UnwrapTransactionLine(tampered); err != nil || !isTx || sumOK || len(recs) != 1 {
		t.Fatalf("UnwrapTransactionLine tampered checksum: isTx=%v sumOK=%v len=%d err=%v", isTx, sumOK, len(recs), err)
	}
	if recs, isTx, sumOK, err := UnwrapTransactionLine([]byte(`{"type":"message","content":"mentions \"journal\""}`)); err != nil || isTx || !sumOK || recs != nil {
		t.Fatalf("UnwrapTransactionLine flat record: isTx=%v sumOK=%v recs=%v err=%v", isTx, sumOK, recs, err)
	}
	if _, _, _, err := UnwrapTransactionLine([]byte(`{"journal":"denova.conversation.unknown","version":1,"records":[{"type":"message"}]}`)); err == nil {
		t.Fatalf("expected error for unrecognized journal discriminator")
	}
	hasher := sha256.New()
	for _, raw := range []string{
		strings.Repeat("a", 15) + "\r\n", strings.Repeat("b", 15) + "\r\r\n",
		strings.Repeat("c", 16) + "\r\n", strings.Repeat("d", 15) + "\r",
		strings.Repeat("e", 37) + "\n", strings.Repeat("f", 25), "   \r\n",
	} {
		rawLen, blank, digest, _, err := skipOrHashLine(bufio.NewReaderSize(strings.NewReader(raw), 16), hasher, true)
		mustOK(t, err)
		trimmed := trimRecord([]byte(raw))
		wantBlank := len(bytes.TrimSpace(trimmed)) == 0
		if rawLen != int64(len(raw)) || blank != wantBlank || (!wantBlank && digest != recordSHA256(trimmed)) {
			t.Fatalf("input %q: len=%d blank=%v digest=%s", raw, rawLen, blank, digest)
		}
	}
}

func BenchmarkReadRangeOldTransactions(b *testing.B) {
	j, _ := largeJournal(b, 1300, 40<<10)
	defer j.Close()
	b.ResetTimer()
	for range b.N {
		for cursor := Cursor(800); cursor < 820; cursor++ {
			if _, err := j.ReadRange(context.Background(), Range{After: cursor - 1, Through: cursor}); err != nil {
				b.Fatal(err)
			}
		}
	}
}
