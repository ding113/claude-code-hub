package sse

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReader(t *testing.T) {
	long := strings.Repeat("y", 200<<10)
	stream := ": comment\n\nevent: a\ndata: 1\ndata: 2\nid: 7\n\ndata: " + long + "\r\n\r\ndata: tail"
	r := NewReader(strings.NewReader(stream))
	ev, err := r.Next()
	if err != nil || ev.Name != "a" || string(ev.Data) != "1\n2" || ev.ID != "7" {
		t.Fatalf("first event %+v err %v", ev, err)
	}
	ev, err = r.Next()
	if err != nil || len(ev.Data) != len(long) {
		t.Fatalf("long event len %d err %v", len(ev.Data), err)
	}
	if _, err = r.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated tail err = %v", err)
	}
	if _, err = NewReader(strings.NewReader("data: x\n\n")).Next(); err != nil {
		t.Fatal(err)
	}
	if _, err = NewReader(strings.NewReader("")).Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("empty err = %v", err)
	}
}
