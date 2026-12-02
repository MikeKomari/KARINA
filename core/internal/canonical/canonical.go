// Package canonical implements KARINA's deterministic, length-prefixed binary
// encoding used for every signature and hash (docs/ADR-003 §1). It is not JSON
// on purpose: there is exactly one byte sequence for a given value.
package canonical

import (
	"bytes"
	"encoding/binary"
	"errors"
	"sort"
	"time"

	"github.com/google/uuid"
)

// Domain separation tags. A signature over one kind can never verify as another.
const (
	TagMandate     = "KARINA-MANDATE-v1"
	TagAuthRequest = "KARINA-AUTHREQ-v2" // v2 adds delivery_address
	TagToken       = "KARINA-TOKEN-v2"   //nolint:gosec // domain-separation label, not a credential; v2 binds the delivery address hash
	TagAudit       = "KARINA-AUDIT-v1"
	TagCheckpoint  = "KARINA-CHECKPOINT-v1"
	TagReceipt     = "KARINA-RAIL-RECEIPT-v1"
)

// Encoder writes tagged fields in the order they are called.
type Encoder struct{ buf bytes.Buffer }

// New starts an encoding with a domain tag followed by a 0x00 byte.
func New(tag string) *Encoder {
	e := &Encoder{}
	e.buf.WriteString(tag)
	e.buf.WriteByte(0)
	return e
}

// Bytes returns the encoded bytes.
func (e *Encoder) Bytes() []byte { return append([]byte(nil), e.buf.Bytes()...) }

func (e *Encoder) u32(n int) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(n))
	e.buf.Write(b[:])
}

// UUID writes 16 raw bytes.
func (e *Encoder) UUID(tag byte, u uuid.UUID) *Encoder {
	e.buf.WriteByte(tag)
	e.buf.Write(u[:])
	return e
}

// Int64 writes 8 bytes big-endian.
func (e *Encoder) Int64(tag byte, v int64) *Encoder {
	e.buf.WriteByte(tag)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(v))
	e.buf.Write(b[:])
	return e
}

// Time writes microseconds since Unix epoch (UTC) as int64.
func (e *Encoder) Time(tag byte, t time.Time) *Encoder { return e.Int64(tag, t.UTC().UnixMicro()) }

// String writes uint32 length + UTF-8 bytes.
func (e *Encoder) String(tag byte, s string) *Encoder {
	e.buf.WriteByte(tag)
	e.u32(len(s))
	e.buf.WriteString(s)
	return e
}

// Raw writes uint32 length + raw bytes.
func (e *Encoder) Raw(tag byte, b []byte) *Encoder {
	e.buf.WriteByte(tag)
	e.u32(len(b))
	e.buf.Write(b)
	return e
}

// UUIDList writes count + items sorted ascending by bytes.
func (e *Encoder) UUIDList(tag byte, xs []uuid.UUID) *Encoder {
	s := append([]uuid.UUID(nil), xs...)
	sort.Slice(s, func(i, j int) bool { return bytes.Compare(s[i][:], s[j][:]) < 0 })
	e.buf.WriteByte(tag)
	e.u32(len(s))
	for _, u := range s {
		e.buf.Write(u[:])
	}
	return e
}

// StringList writes count + items sorted ascending by bytes, each length-prefixed.
func (e *Encoder) StringList(tag byte, xs []string) *Encoder {
	s := append([]string(nil), xs...)
	sort.Strings(s)
	e.buf.WriteByte(tag)
	e.u32(len(s))
	for _, x := range s {
		e.u32(len(x))
		e.buf.WriteString(x)
	}
	return e
}

// ErrMalformed is returned when decoding fails.
var ErrMalformed = errors.New("canonical: malformed input")

// Decoder reads fields written by Encoder, in the same order.
type Decoder struct {
	b   []byte
	err error
}

// NewDecoder checks the domain tag and returns a decoder positioned after it.
func NewDecoder(tag string, b []byte) *Decoder {
	p := []byte(tag + "\x00")
	if !bytes.HasPrefix(b, p) {
		return &Decoder{err: ErrMalformed}
	}
	return &Decoder{b: b[len(p):]}
}

// Err returns the first decode error, or ErrMalformed if trailing bytes remain.
func (d *Decoder) Err() error {
	if d.err == nil && len(d.b) != 0 {
		return ErrMalformed
	}
	return d.err
}

func (d *Decoder) take(n int) []byte {
	if d.err != nil || len(d.b) < n || n < 0 {
		d.err = ErrMalformed
		return nil
	}
	out := d.b[:n]
	d.b = d.b[n:]
	return out
}

func (d *Decoder) tag(t byte) {
	if b := d.take(1); d.err == nil && b[0] != t {
		d.err = ErrMalformed
	}
}

// UUID reads a tagged UUID.
func (d *Decoder) UUID(t byte) uuid.UUID {
	d.tag(t)
	var u uuid.UUID
	copy(u[:], d.take(16))
	return u
}

// Int64 reads a tagged int64.
func (d *Decoder) Int64(t byte) int64 {
	d.tag(t)
	b := d.take(8)
	if d.err != nil {
		return 0
	}
	return int64(binary.BigEndian.Uint64(b))
}

// Time reads a tagged timestamp.
func (d *Decoder) Time(t byte) time.Time { return time.UnixMicro(d.Int64(t)).UTC() }

// String reads a tagged string.
func (d *Decoder) String(t byte) string {
	d.tag(t)
	lb := d.take(4)
	if d.err != nil {
		return ""
	}
	return string(d.take(int(binary.BigEndian.Uint32(lb))))
}

// Raw reads tagged length-prefixed bytes.
func (d *Decoder) Raw(t byte) []byte {
	d.tag(t)
	lb := d.take(4)
	if d.err != nil {
		return nil
	}
	return append([]byte(nil), d.take(int(binary.BigEndian.Uint32(lb)))...)
}
