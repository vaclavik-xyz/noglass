package battery

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf16"
)

// bplistUID is an NSKeyedArchiver object reference (binary plist marker 0x8n).
type bplistUID uint64

// parseBinaryPlist decodes a "bplist00" document into plain Go values:
// map[string]any, []any, int64, float64, bool, string, []byte, bplistUID, nil.
// It exists so noglass can read powerd's charging policy without cgo or a
// third-party plist dependency; it supports only what Apple's encoders emit.
func parseBinaryPlist(data []byte) (any, error) {
	if len(data) < 40 || !bytes.HasPrefix(data, []byte("bplist00")) {
		return nil, errors.New("not a bplist00 document")
	}
	tr := data[len(data)-32:]
	p := &bplistParser{
		data:       data,
		offsetSize: int(tr[6]),
		refSize:    int(tr[7]),
	}
	numObjects := binary.BigEndian.Uint64(tr[8:16])
	top := binary.BigEndian.Uint64(tr[16:24])
	tableOff := binary.BigEndian.Uint64(tr[24:32])
	if p.offsetSize < 1 || p.offsetSize > 8 || p.refSize < 1 || p.refSize > 8 {
		return nil, errors.New("bplist: invalid trailer sizes")
	}
	if numObjects == 0 || numObjects > uint64(len(data)) || top >= numObjects ||
		tableOff+numObjects*uint64(p.offsetSize) > uint64(len(data)-32) {
		return nil, errors.New("bplist: invalid trailer")
	}
	p.offsets = make([]uint64, numObjects)
	for i := range p.offsets {
		start := int(tableOff) + i*p.offsetSize
		p.offsets[i] = readUint(data[start : start+p.offsetSize])
	}
	return p.object(top, 0)
}

type bplistParser struct {
	data       []byte
	offsets    []uint64
	offsetSize int
	refSize    int
}

func readUint(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

func (p *bplistParser) bytesAt(off, n uint64) ([]byte, error) {
	if off > uint64(len(p.data)) || n > uint64(len(p.data))-off {
		return nil, errors.New("bplist: object out of range")
	}
	return p.data[off : off+n], nil
}

// count returns the length encoded in a marker's low nibble (0xF means a
// following int object holds it) and the offset where the payload begins.
func (p *bplistParser) count(off uint64, nibble byte) (uint64, uint64, error) {
	if nibble != 0x0F {
		return uint64(nibble), off + 1, nil
	}
	hdr, err := p.bytesAt(off+1, 1)
	if err != nil {
		return 0, 0, err
	}
	if hdr[0]&0xF0 != 0x10 {
		return 0, 0, errors.New("bplist: bad length marker")
	}
	n := uint64(1) << (hdr[0] & 0x0F)
	b, err := p.bytesAt(off+2, n)
	if err != nil {
		return 0, 0, err
	}
	return readUint(b), off + 2 + n, nil
}

func (p *bplistParser) ref(off uint64, i uint64) (uint64, error) {
	b, err := p.bytesAt(off+i*uint64(p.refSize), uint64(p.refSize))
	if err != nil {
		return 0, err
	}
	return readUint(b), nil
}

func (p *bplistParser) object(idx uint64, depth int) (any, error) {
	if depth > 64 {
		return nil, errors.New("bplist: nesting too deep")
	}
	if idx >= uint64(len(p.offsets)) {
		return nil, errors.New("bplist: object reference out of range")
	}
	off := p.offsets[idx]
	m, err := p.bytesAt(off, 1)
	if err != nil {
		return nil, err
	}
	marker := m[0]
	hi, lo := marker&0xF0, marker&0x0F
	switch hi {
	case 0x00:
		switch marker {
		case 0x08:
			return false, nil
		case 0x09:
			return true, nil
		}
		return nil, nil
	case 0x10:
		b, err := p.bytesAt(off+1, uint64(1)<<lo)
		if err != nil {
			return nil, err
		}
		return int64(readUint(b)), nil
	case 0x20:
		b, err := p.bytesAt(off+1, uint64(1)<<lo)
		if err != nil {
			return nil, err
		}
		switch len(b) {
		case 4:
			return float64(math.Float32frombits(uint32(readUint(b)))), nil
		case 8:
			return math.Float64frombits(readUint(b)), nil
		}
		return nil, errors.New("bplist: bad real size")
	case 0x30:
		b, err := p.bytesAt(off+1, 8)
		if err != nil {
			return nil, err
		}
		return math.Float64frombits(readUint(b)), nil
	case 0x40, 0x50:
		n, start, err := p.count(off, lo)
		if err != nil {
			return nil, err
		}
		b, err := p.bytesAt(start, n)
		if err != nil {
			return nil, err
		}
		if hi == 0x40 {
			return append([]byte(nil), b...), nil
		}
		return string(b), nil
	case 0x60:
		n, start, err := p.count(off, lo)
		if err != nil {
			return nil, err
		}
		b, err := p.bytesAt(start, n*2)
		if err != nil {
			return nil, err
		}
		u := make([]uint16, n)
		for i := range u {
			u[i] = binary.BigEndian.Uint16(b[i*2:])
		}
		return string(utf16.Decode(u)), nil
	case 0x80:
		b, err := p.bytesAt(off+1, uint64(lo)+1)
		if err != nil {
			return nil, err
		}
		return bplistUID(readUint(b)), nil
	case 0xA0:
		n, start, err := p.count(off, lo)
		if err != nil {
			return nil, err
		}
		out := make([]any, 0, min(n, 1024))
		for i := uint64(0); i < n; i++ {
			r, err := p.ref(start, i)
			if err != nil {
				return nil, err
			}
			v, err := p.object(r, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case 0xD0:
		n, start, err := p.count(off, lo)
		if err != nil {
			return nil, err
		}
		out := make(map[string]any, min(n, 1024))
		for i := uint64(0); i < n; i++ {
			kr, err := p.ref(start, i)
			if err != nil {
				return nil, err
			}
			vr, err := p.ref(start, n+i)
			if err != nil {
				return nil, err
			}
			k, err := p.object(kr, depth+1)
			if err != nil {
				return nil, err
			}
			ks, ok := k.(string)
			if !ok {
				return nil, errors.New("bplist: non-string dictionary key")
			}
			v, err := p.object(vr, depth+1)
			if err != nil {
				return nil, err
			}
			out[ks] = v
		}
		return out, nil
	}
	return nil, fmt.Errorf("bplist: unsupported marker 0x%02x", marker)
}
