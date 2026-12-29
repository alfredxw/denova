package googlegenerativeai

import (
	"bufio"
	"io"
	"mime"
	"net/http"
)

// The Gemini SDK currently treats SSE comments as invalid chunks. Strip
// comments and orphan empty events above llmhttp liveness tracking so raw
// provider heartbeats refresh stream idle timers before reaching the SDK.
func ignoreSSEComments(response *http.Response) {
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "text/event-stream" {
		return
	}
	response.Body = &sseCommentBody{
		ReadCloser: response.Body,
		reader:     bufio.NewReader(response.Body),
	}
	response.ContentLength = -1
	response.Header.Del("Content-Length")
}

type sseCommentBody struct {
	io.ReadCloser
	reader    *bufio.Reader
	pending   []byte
	err       error
	continued bool
	discard   bool
	eventOpen bool
}

func (body *sseCommentBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(body.pending) == 0 && body.err == nil {
		fragment, err := body.reader.ReadSlice('\n')
		if !body.continued {
			switch {
			case len(fragment) > 0 && fragment[0] == ':':
				body.discard = true
			case string(fragment) == "\n" || string(fragment) == "\r\n":
				// Keep the separator after a real event; an orphan blank line
				// can otherwise be combined with the SDK's next token.
				body.discard = !body.eventOpen
				body.eventOpen = false
			default:
				body.discard = false
				body.eventOpen = true
			}
		}
		// ReadSlice may return partial fragments for long lines; keep the line
		// classification across fragments without buffering the full line.
		body.continued = err == bufio.ErrBufferFull
		if !body.continued {
			body.err = err
		}
		if !body.discard {
			body.pending = fragment
		}
	}
	if len(body.pending) == 0 {
		return 0, body.err
	}
	n := copy(p, body.pending)
	body.pending = body.pending[n:]
	return n, nil
}
