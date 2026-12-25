package llm

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

const maxEvent = 8 << 20

// SSE reads the data payloads of a server-sent event stream.
type SSE struct{ r *bufio.Reader }

// NewSSE keeps its buffer small: events are, and thousands of streams may be open.
func NewSSE(r io.Reader) *SSE { return &SSE{bufio.NewReaderSize(r, 4<<10)} }

// Next returns the next event's data, or io.EOF at the end of the stream.
func (s *SSE) Next() ([]byte, error) {
	var data []byte
	seen := false
	for {
		line, err := s.r.ReadBytes('\n')
		trimmed := bytes.TrimRight(line, "\r\n")
		if v, ok := bytes.CutPrefix(trimmed, []byte("data:")); ok {
			if seen {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(v, []byte(" "))...)
			seen = true
			if len(data) > maxEvent {
				return nil, errors.New("sse event too large")
			}
		}
		if err != nil {
			if seen && errors.Is(err, io.EOF) {
				return data, nil
			}
			return nil, err
		}
		if len(trimmed) == 0 && seen {
			return data, nil
		}
	}
}
