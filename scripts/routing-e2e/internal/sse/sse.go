// Package sse is a minimal Server-Sent Events reader for test clients.
package sse

import (
	"bufio"
	"bytes"
	"io"
)

// Event is one dispatched SSE event.
type Event struct {
	Name string
	Data []byte
	ID   string
}

// Reader parses an SSE stream.
type Reader struct {
	br *bufio.Reader
}

// NewReader wraps r.
func NewReader(r io.Reader) *Reader {
	return &Reader{br: bufio.NewReaderSize(r, 64<<10)}
}

// readLine returns one line without its terminator; lines may be arbitrarily long.
func (r *Reader) readLine() ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.br.ReadSlice('\n')
		buf = append(buf, chunk...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if err == io.EOF && len(buf) > 0 {
				return bytes.TrimRight(buf, "\r\n"), nil
			}
			return nil, err
		}
		return bytes.TrimRight(buf, "\r\n"), nil
	}
}

// Next returns the next event. It returns io.EOF after a clean end of stream
// and io.ErrUnexpectedEOF when the stream ends inside an event.
func (r *Reader) Next() (Event, error) {
	var ev Event
	var data [][]byte
	pending := false
	for {
		line, err := r.readLine()
		if err != nil {
			if err == io.EOF && pending {
				return ev, io.ErrUnexpectedEOF
			}
			return ev, err
		}
		if len(line) == 0 {
			if !pending {
				continue
			}
			ev.Data = bytes.Join(data, []byte("\n"))
			return ev, nil
		}
		if line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		pending = true
		switch string(field) {
		case "event":
			ev.Name = string(value)
		case "data":
			data = append(data, append([]byte(nil), value...))
		case "id":
			ev.ID = string(value)
		}
	}
}
