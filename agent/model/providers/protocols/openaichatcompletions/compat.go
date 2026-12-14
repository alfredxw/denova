package openaichatcompletions

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func stripInlineThink(msg *agentschema.Message) {
	if msg == nil || msg.Content == "" {
		return
	}
	var repair inlineThinkStreamRepair
	var content, thinking strings.Builder
	emit := func(m *agentschema.Message) {
		content.WriteString(m.Content)
		thinking.WriteString(m.ReasoningContent)
	}
	repair.push(&agentschema.Message{Role: agentschema.Assistant, Content: msg.Content}, emit)
	repair.flush(emit)
	if t := strings.TrimSpace(thinking.String()); t != "" && strings.TrimSpace(msg.ReasoningContent) == "" {
		msg.ReasoningContent = thinking.String()
	}
	msg.Content = strings.TrimLeft(content.String(), " \t\r\n")
}

func emptyMessage(m *agentschema.Message) bool {
	return m.Content == "" && m.ReasoningContent == "" && len(m.ToolCalls) == 0 &&
		len(m.MultiContent) == 0 && len(m.UserInputMultiContent) == 0 &&
		len(m.AssistantGenMultiContent) == 0 && m.ResponseMeta == nil && len(m.Extra) == 0
}

type inlineThinkStreamRepair struct {
	buffer  string
	inThink bool
}

func (r *inlineThinkStreamRepair) push(frame *agentschema.Message, emit func(*agentschema.Message)) {
	if frame == nil {
		return
	}
	if frame.Content == "" {
		emit(frame)
		return
	}
	if frame.ReasoningContent != "" {
		emit(frameWithText(frame, frame.ReasoningContent, true))
	}
	r.buffer += frame.Content
	r.drain(frame, emit)
}

func (r *inlineThinkStreamRepair) flush(emit func(*agentschema.Message)) {
	if r.buffer == "" {
		return
	}
	emit(frameWithText(&agentschema.Message{Role: agentschema.Assistant}, r.buffer, r.inThink))
	r.buffer, r.inThink = "", false
}

func (r *inlineThinkStreamRepair) drain(base *agentschema.Message, emit func(*agentschema.Message)) {
	const openTag, closeTag = "<think>", "</think>"
	for r.buffer != "" {
		lower := strings.ToLower(r.buffer)
		if r.inThink {
			if idx := strings.Index(lower, closeTag); idx >= 0 {
				if idx > 0 {
					emit(frameWithText(base, r.buffer[:idx], true))
				}
				r.buffer, r.inThink = strings.TrimLeft(r.buffer[idx+len(closeTag):], " \t\r\n"), false
				continue
			}
			keep := partialTagSuffixLen(r.buffer, closeTag)
			if len(r.buffer) > keep {
				emit(frameWithText(base, r.buffer[:len(r.buffer)-keep], true))
				r.buffer = r.buffer[len(r.buffer)-keep:]
			}
			return
		}
		openIdx, closeIdx := strings.Index(lower, openTag), strings.Index(lower, closeTag)
		if closeIdx >= 0 && (openIdx < 0 || closeIdx < openIdx) {
			if closeIdx > 0 {
				emit(frameWithText(base, r.buffer[:closeIdx], true))
			}
			r.buffer = strings.TrimLeft(r.buffer[closeIdx+len(closeTag):], " \t\r\n")
			continue
		}
		if openIdx >= 0 {
			if openIdx > 0 {
				emit(frameWithText(base, r.buffer[:openIdx], false))
			}
			r.buffer, r.inThink = r.buffer[openIdx+len(openTag):], true
			continue
		}
		keep := partialTagSuffixLen(r.buffer, openTag, closeTag)
		if len(r.buffer) > keep {
			emit(frameWithText(base, r.buffer[:len(r.buffer)-keep], false))
			r.buffer = r.buffer[len(r.buffer)-keep:]
		}
		return
	}
}

func frameWithText(base *agentschema.Message, text string, thinking bool) *agentschema.Message {
	msg := agentschema.Message{Role: agentschema.Assistant}
	if base != nil {
		msg = *base
	}
	msg.Content, msg.ReasoningContent, msg.ToolCalls = "", "", nil
	if thinking {
		msg.ReasoningContent = text
	} else {
		msg.Content = text
	}
	return &msg
}

func partialTagSuffixLen(value string, tags ...string) int {
	best := 0
	for _, tag := range tags {
		for n := min(len(value), len(tag)-1); n > best; n-- {
			if strings.EqualFold(value[len(value)-n:], tag[:n]) {
				best = n
				break
			}
		}
	}
	return best
}

// wrapSSEHeartbeatClient filters SSE heartbeat/comment-only events before the
// OpenAI SDK parses the stream so long reasoning requests do not look broken.
func wrapSSEHeartbeatClient(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	clone := *client
	if _, ok := clone.Transport.(*sseHeartbeatTransport); ok {
		return &clone
	}
	base := clone.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	clone.Transport = &sseHeartbeatTransport{base: base}
	return &clone
}

type sseHeartbeatTransport struct{ base http.RoundTripper }

func (t *sseHeartbeatTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 ||
		(!strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") &&
			!strings.Contains(strings.ToLower(req.Header.Get("Accept")), "text/event-stream")) {
		return resp, err
	}
	resp.Body = newSSEHeartbeatBody(resp.Body)
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	return resp, nil
}

type sseHeartbeatBody struct {
	*io.PipeReader
	source    io.Closer
	closeOnce sync.Once
	closeErr  error
}

func (b *sseHeartbeatBody) Close() error {
	if err := b.PipeReader.Close(); err != nil {
		_ = b.closeSource()
		return err
	}
	return b.closeSource()
}

func (b *sseHeartbeatBody) closeSource() error {
	b.closeOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				b.closeErr = fmt.Errorf("providercompat SSE source close panic: %v", r)
			}
		}()
		b.closeErr = b.source.Close()
	})
	return b.closeErr
}

func newSSEHeartbeatBody(source io.ReadCloser) io.ReadCloser {
	pr, pw := io.Pipe()
	body := &sseHeartbeatBody{PipeReader: pr, source: source}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				_ = pw.CloseWithError(fmt.Errorf("providercompat SSE heartbeat filter panic: %v", r))
			}
			_ = body.closeSource()
		}()
		reader := bufio.NewReader(source)
		var event bytes.Buffer
		flush := func(delim []byte) error {
			if event.Len() == 0 {
				return nil
			}
			filtered := filterSSEEvent(event.Bytes(), len(delim) > 0)
			event.Reset()
			if len(filtered) == 0 {
				return nil
			}
			if _, err := pw.Write(filtered); err != nil {
				return err
			}
			if len(delim) > 0 {
				_, err := pw.Write(delim)
				return err
			}
			return nil
		}
		for {
			line, readErr := reader.ReadBytes('\n')
			if len(line) > 0 {
				if len(bytes.TrimSpace(line)) == 0 && bytes.HasSuffix(line, []byte{'\n'}) {
					delim := []byte{'\n'}
					if bytes.HasSuffix(line, []byte{'\r', '\n'}) {
						delim = []byte{'\r', '\n'}
					}
					if err := flush(delim); err != nil {
						_ = pw.CloseWithError(err)
						return
					}
				} else if _, err := event.Write(line); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
			}
			if readErr != nil {
				if err := flush(nil); err != nil {
					_ = pw.CloseWithError(err)
				} else if readErr == io.EOF {
					_ = pw.Close()
				} else {
					_ = pw.CloseWithError(readErr)
				}
				return
			}
		}
	}()
	return body
}

func filterSSEEvent(event []byte, delimited bool) []byte {
	var filtered, data bytes.Buffer
	eventType, hasData := "", false
	for _, line := range bytes.SplitAfter(event, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		name, value, found := bytes.Cut(trimmed, []byte{':'})
		if len(trimmed) == 0 || !found {
			continue
		}
		value = bytes.TrimPrefix(value, []byte{' '})
		switch strings.ToLower(string(name)) {
		case "event":
			eventType = strings.ToLower(strings.TrimSpace(string(value)))
			_, _ = filtered.Write(line)
		case "data":
			hasData = true
			_, _ = data.Write(value)
			_ = data.WriteByte('\n')
			_, _ = filtered.Write(line)
		}
	}
	if isSSEHeartbeat(eventType) || isSSEHeartbeat(data.String()) {
		return nil
	}
	if !hasData {
		if delimited {
			return nil
		}
		return event
	}
	return filtered.Bytes()
}

func isSSEHeartbeat(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "ping", "heartbeat", "keep-alive", "keepalive":
		return true
	}
	return false
}
