package book

import "testing"

func TestDecodeNovelTextBytesKeepsValidUTF8WithReplacementChar(t *testing.T) {
	input := "第一章 惊蛰\n正文\ufffd\n第二章 开门\n正文\n"
	got, err := decodeNovelTextBytes([]byte(input))
	if err != nil {
		t.Fatalf("decodeNovelTextBytes failed: %v", err)
	}
	if got != input {
		t.Fatalf("valid UTF-8 should be returned unchanged, got %q", got)
	}
}
