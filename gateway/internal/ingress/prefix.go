package ingress

import (
	"bufio"
	"encoding/binary"
	"io"
)

// Prefix keeps the exact upstream read boundaries used by the SSE fixer.
// Only the /forward goroutine appends, replays and releases a prefix.
type Prefix struct {
	storage *Storage
	chunks  [][]byte
	held    int64
	spill   *spillWriter
}

func (s *Storage) NewPrefix() *Prefix {
	return &Prefix{storage: s}
}

// Append returns an immutable copy for the concurrent gate reader. Once
// the memory budget fills, append the rest to a single unlinked file.
func (p *Prefix) Append(chunk []byte) ([]byte, error) {
	// Include space for the slice descriptors and allocation rounding.
	// A stream of tiny reads must not grow an unbounded slice table.
	charge := int64(len(chunk)) + 64
	if p.spill == nil && reserveBytes(&p.storage.buffered, charge, p.storage.Prebuffer) {
		p.held += charge
		data := make([]byte, len(chunk))
		copy(data, chunk)
		p.chunks = append(p.chunks, data)
		return data, nil
	}
	if p.spill == nil {
		spill, err := p.storage.newSpill()
		if err != nil {
			return nil, err
		}
		p.spill = spill
	}
	frame := make([]byte, 4+len(chunk))
	binary.LittleEndian.PutUint32(frame, uint32(len(chunk)))
	copy(frame[4:], chunk)
	if _, err := p.spill.Write(frame); err != nil {
		return nil, err
	}
	return frame[4:], nil
}

// Replay borrows the same scratch buffer used for the upstream reads.
// A stalled client must keep its reservation until the write finishes.
func (p *Prefix) Replay(scratch []byte, emit func([]byte) error) error {
	defer p.Close()
	for _, chunk := range p.chunks {
		if err := emit(chunk); err != nil {
			return err
		}
	}
	if p.spill == nil {
		return nil
	}
	file := p.spill
	reader := bufio.NewReader(io.NewSectionReader(file.file, 0, file.reserved))
	var size [4]byte
	for {
		if _, err := io.ReadFull(reader, size[:]); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		n := binary.LittleEndian.Uint32(size[:])
		if n > uint32(len(scratch)) {
			return io.ErrShortBuffer
		}
		if _, err := io.ReadFull(reader, scratch[:n]); err != nil {
			return err
		}
		if err := emit(scratch[:n]); err != nil {
			return err
		}
	}
}

func (p *Prefix) Close() {
	if p.spill != nil {
		p.spill.close()
		p.spill = nil
	}
	if p.held != 0 {
		p.chunks = nil
		p.storage.buffered.Add(-p.held)
		p.held = 0
	}
}
