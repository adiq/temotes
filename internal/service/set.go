package service

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unsafe"

	"github.com/cespare/xxhash/v2"

	"github.com/adiq/temotes/internal/emote"
)

// Encoder turns a provider's emotes into one API version's JSON array
// ELEMENTS: the encoded emotes joined by commas, without the surrounding
// brackets ("" for no emotes). API packages register one each; the service
// runs every registered encoder once per set load, so serving a set never
// marshals anything.
type Encoder struct {
	// Name identifies the encoder ("v1", "v2"). Unique per Service.
	Name string
	// Encode must be deterministic and safe for concurrent use.
	Encode func([]emote.Emote) []byte
}

// EncoderID is the position of an encoder registered with the Service,
// resolved once by name with (*Service).EncoderID.
type EncoderID int

// Set is one provider's emotes for one scope, as cached. It is immutable
// once built and shared by every request that reads it.
type Set struct {
	provider  emote.Provider
	emotes    []emote.Emote
	fragments [][]byte // by EncoderID
	index     map[string]int32
	hash      uint64
	weight    uint32
}

// Provider is the provider the set belongs to.
func (s *Set) Provider() emote.Provider { return s.provider }

// Emotes returns the normalised emotes in upstream order. The slice and its
// contents are shared: callers must not modify them.
func (s *Set) Emotes() []emote.Emote { return s.emotes }

// Len is the number of emotes.
func (s *Set) Len() int { return len(s.emotes) }

// Fragment returns the pre-encoded array elements for an encoder.
func (s *Set) Fragment(id EncoderID) []byte { return s.fragments[id] }

// Hash is a content hash over every fragment and the normalised emotes:
// equal hashes mean identical data and output for every API version. It is
// stable across processes.
func (s *Set) Hash() uint64 { return s.hash }

// Lookup returns the first emote whose code is exactly code (case-sensitive),
// in O(1).
func (s *Set) Lookup(code string) (*emote.Emote, bool) {
	i, ok := s.index[code]
	if !ok {
		return nil, false
	}
	return &s.emotes[i], true
}

// buildSet derives fragments, hash, index and weight from emotes.
func buildSet(p emote.Provider, emotes []emote.Emote, encoders []Encoder) *Set {
	s := &Set{
		provider:  p,
		emotes:    emotes,
		fragments: make([][]byte, len(encoders)),
		index:     make(map[string]int32, len(emotes)),
	}
	var d xxhash.Digest
	d.Reset()
	_, _ = d.WriteString(string(p))
	for i, enc := range encoders {
		f := enc.Encode(emotes)
		s.fragments[i] = f[:len(f):len(f)]
		_, _ = d.Write([]byte{0xff, byte(i)})
		_, _ = d.Write(f)
	}
	// The normalised emotes too: a fragment may hold only part of them (a
	// default view), while filtered responses keyed by this hash read all.
	if enc, err := (setCodec{}).Encode(s); err == nil {
		_, _ = d.Write([]byte{0xfe})
		_, _ = d.Write(enc)
	}
	s.hash = d.Sum64()
	for i := range emotes {
		if _, dup := s.index[emotes[i].Code]; !dup {
			s.index[emotes[i].Code] = int32(i)
		}
	}
	s.weight = weighSet(s)
	return s
}

// weighSet approximates the set's resident memory in bytes: the emote and
// image structs and their strings, the fragments, and the code index.
func weighSet(s *Set) uint32 {
	const (
		emoteSize   = int(unsafe.Sizeof(emote.Emote{}))
		imageSize   = int(unsafe.Sizeof(emote.Image{}))
		mapEntry    = 48 // bucket share per entry: key header, int32 value, overhead
		setOverhead = int(unsafe.Sizeof(Set{})) + 64
	)
	n := setOverhead
	for i := range s.emotes {
		e := &s.emotes[i]
		n += emoteSize + len(e.ID) + len(e.Code) + mapEntry
		n += len(e.Images) * imageSize
		for j := range e.Images {
			n += len(e.Images[j].URL)
		}
	}
	for _, f := range s.fragments {
		n += len(f) + 24
	}
	return uint32(min(n, 1<<32-1))
}

// ---- shared-tier codec --------------------------------------------------------

// setCodecVersion prefixes every encoded set; bump it when the layout
// changes so old entries decode as misses.
const setCodecVersion = 1

// setCodec stores only the normalised emotes, compactly; fragments, index
// and hash are rebuilt on decode (the cache zstd-compresses the payload).
type setCodec struct{ encoders []Encoder }

func (c setCodec) Encode(s *Set) ([]byte, error) {
	if s == nil {
		return nil, errors.New("service: nil set")
	}
	n := 16 + len(s.provider)
	for i := range s.emotes {
		e := &s.emotes[i]
		n += 8 + len(e.ID) + len(e.Code) + len(e.Provider)
		for j := range e.Images {
			im := &e.Images[j]
			n += 16 + len(im.Format) + len(im.Theme) + len(im.URL)
		}
	}
	b := make([]byte, 0, n)
	b = append(b, setCodecVersion)
	b = appendStr(b, string(s.provider))
	b = binary.AppendUvarint(b, uint64(len(s.emotes)))
	for i := range s.emotes {
		e := &s.emotes[i]
		b = appendStr(b, e.ID)
		b = appendStr(b, e.Code)
		b = appendStr(b, string(e.Provider))
		b = append(b, flags(e.Animated, e.ZeroWidth))
		b = binary.AppendUvarint(b, uint64(len(e.Images)))
		for j := range e.Images {
			im := &e.Images[j]
			b = binary.AppendUvarint(b, uint64(im.Scale))
			b = appendStr(b, string(im.Format))
			b = append(b, flags(im.Animated, false))
			b = appendStr(b, string(im.Theme))
			b = appendStr(b, im.URL)
			b = binary.AppendUvarint(b, uint64(im.Width))
			b = binary.AppendUvarint(b, uint64(im.Height))
		}
	}
	return b, nil
}

func (c setCodec) Decode(b []byte) (*Set, error) {
	r := reader{b: b}
	if v := r.byte(); v != setCodecVersion {
		return nil, fmt.Errorf("service: set codec version %d, want %d", v, setCodecVersion)
	}
	p := emote.Provider(r.str())
	n := r.count(8)
	emotes := make([]emote.Emote, n)
	for i := range emotes {
		e := &emotes[i]
		e.ID = r.str()
		e.Code = r.str()
		e.Provider = emote.Provider(r.str())
		f := r.byte()
		e.Animated, e.ZeroWidth = f&1 != 0, f&2 != 0
		if m := r.count(8); m > 0 {
			e.Images = make([]emote.Image, m)
		}
		for j := range e.Images {
			im := &e.Images[j]
			im.Scale = int(r.uvarint())
			im.Format = emote.Format(r.str())
			im.Animated = r.byte()&1 != 0
			im.Theme = emote.Theme(r.str())
			im.URL = r.str()
			im.Width = int(r.uvarint())
			im.Height = int(r.uvarint())
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	if len(r.b) != 0 {
		return nil, errors.New("service: trailing bytes in encoded set")
	}
	return buildSet(p, emotes, c.encoders), nil
}

func flags(a, b bool) byte {
	var f byte
	if a {
		f |= 1
	}
	if b {
		f |= 2
	}
	return f
}

func appendStr(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

var errCorrupt = errors.New("service: corrupt encoded set")

type reader struct {
	b   []byte
	err error
}

func (r *reader) byte() byte {
	if r.err != nil || len(r.b) == 0 {
		r.err = errCorrupt
		return 0
	}
	c := r.b[0]
	r.b = r.b[1:]
	return c
}

func (r *reader) uvarint() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 || v > 1<<31 {
		r.err = errCorrupt
		return 0
	}
	r.b = r.b[n:]
	return v
}

// count reads an element count, rejecting counts that cannot fit in the
// remaining input (each element takes at least minSize bytes).
func (r *reader) count(minSize int) int {
	v := r.uvarint()
	if r.err == nil && v > uint64(len(r.b)/max(1, minSize/2)+1) {
		r.err = errCorrupt
		return 0
	}
	return int(v)
}

func (r *reader) str() string {
	n := r.uvarint()
	if r.err != nil {
		return ""
	}
	if uint64(len(r.b)) < n {
		r.err = errCorrupt
		return ""
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s
}
