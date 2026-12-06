package cache

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	small := []byte("hello")
	large := []byte(strings.Repeat(`{"id":"60ae7316f7c927fad14e6ca2","name":"Pog"},`, 200))
	incompressible := make([]byte, 4096)
	for i := range incompressible {
		incompressible[i] = byte(i*7919 + i>>3)
	}
	cases := []struct {
		name           string
		env            envelope
		wantCompressed bool
	}{
		{"small", envelope{storedAt: 123, soft: 10, hard: 20, payload: small}, false},
		{"large", envelope{storedAt: -1, soft: 1e9, hard: 2e9, payload: large}, true},
		{"negative", envelope{storedAt: 1 << 62, soft: 5, hard: 5, negative: true}, false},
		{"empty", envelope{storedAt: 1, soft: 1, hard: 1, payload: []byte{}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := encodeEnvelope(tc.env, 1024)
			if b[0] != envelopeVersion {
				t.Fatalf("version byte = %d", b[0])
			}
			if got := b[1]&flagCompressed != 0; got != tc.wantCompressed {
				t.Fatalf("compressed = %v; want %v", got, tc.wantCompressed)
			}
			if tc.wantCompressed && len(b) >= len(tc.env.payload) {
				t.Fatalf("compressed envelope (%d) not smaller than payload (%d)", len(b), len(tc.env.payload))
			}
			got, err := decodeEnvelope(b)
			if err != nil {
				t.Fatal(err)
			}
			if got.storedAt != tc.env.storedAt || got.soft != tc.env.soft || got.hard != tc.env.hard ||
				got.negative != tc.env.negative || !bytes.Equal(got.payload, tc.env.payload) {
				t.Fatalf("round trip mismatch: %+v vs %+v", got, tc.env)
			}
		})
	}

	// Data that does not shrink is stored raw.
	b := encodeEnvelope(envelope{payload: incompressible}, 1024)
	if b[1]&flagCompressed != 0 {
		// Acceptable only if zstd actually made it smaller.
		if len(b) >= envelopeHeaderLen+len(incompressible) {
			t.Fatal("compressed flag set on data that grew")
		}
	}
	// Compression disabled.
	if b := encodeEnvelope(envelope{payload: large}, -1); b[1]&flagCompressed != 0 {
		t.Fatal("compressed with compression disabled")
	}
}

func TestEnvelopeCorrupt(t *testing.T) {
	large := []byte(strings.Repeat("abcdefgh", 1000))
	good := encodeEnvelope(envelope{storedAt: 1, soft: 1, hard: 2, payload: large}, 1024)
	if good[1]&flagCompressed == 0 {
		t.Fatal("expected compressed fixture")
	}

	mutate := func(f func(b []byte) []byte) []byte {
		c := bytes.Clone(good)
		return f(c)
	}
	cases := map[string]struct {
		b    []byte
		want error
	}{
		"empty":          {nil, errEnvelopeShort},
		"unknownVersion": {mutate(func(b []byte) []byte { b[0] = 2; return b }), errEnvelopeVersion},
		"versionZero":    {mutate(func(b []byte) []byte { b[0] = 0; return b }), errEnvelopeVersion},
		"truncHeader":    {good[:envelopeHeaderLen-1], errEnvelopeShort},
		"unknownFlags":   {mutate(func(b []byte) []byte { b[1] |= 0x80; return b }), errEnvelopeCorrupt},
		"truncPayload":   {good[:len(good)-5], errEnvelopeCorrupt},
		"flippedPayload": {mutate(func(b []byte) []byte { b[len(b)/2] ^= 0xff; return b }), errEnvelopeCorrupt},
		"wrongRawLen":    {mutate(func(b []byte) []byte { b[29]++; return b }), errEnvelopeCorrupt},
		"hugeRawLen":     {mutate(func(b []byte) []byte { b[26] = 0xff; return b }), errEnvelopeCorrupt},
		"negativeSoft":   {mutate(func(b []byte) []byte { b[10] = 0x80; return b }), errEnvelopeCorrupt},
		"rawLenOnPlain": {func() []byte {
			b := encodeEnvelope(envelope{payload: []byte("x")}, 1024)
			b[29] = 1
			return b
		}(), errEnvelopeCorrupt},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := decodeEnvelope(tc.b)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v; want %v", err, tc.want)
			}
		})
	}
}

func TestCacheStoresCompressedEnvelope(t *testing.T) {
	e := newEnv(t, true)
	big := strings.Repeat("emote,", 2000)
	load := func(context.Context) (string, error) { return big, nil }
	if _, _, err := e.c.Get(t.Context(), "k", pol, load); err != nil {
		t.Fatal(err)
	}
	raw, ok, err := e.store.Get(t.Context(), "k")
	if err != nil || !ok {
		t.Fatalf("store: %v %v", ok, err)
	}
	if raw[1]&flagCompressed == 0 || len(raw) >= len(big) {
		t.Fatalf("store entry not compressed: %d bytes", len(raw))
	}
	b, _ := e.replica(t)
	v, m, err := b.Get(t.Context(), "k", pol, func(context.Context) (string, error) {
		return "", errors.New("must not load")
	})
	if err != nil || v != big || m.Source != SourceStore {
		t.Fatalf("replica: len=%d %+v %v", len(v), m, err)
	}
}
