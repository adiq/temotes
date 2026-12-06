package cache

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// Shared-tier envelope, version 1 (all integers big endian):
//
//	[0]      version (1)
//	[1]      flags: bit0 negative, bit1 zstd-compressed payload
//	[2:10]   storedAt, unix nanoseconds
//	[10:18]  soft, nanoseconds (writer's policy; used by Peek)
//	[18:26]  hard, nanoseconds (writer's policy; Negative for negative entries)
//	[26:30]  uncompressed payload length (0 unless compressed)
//	[30:]    payload (Codec output, possibly zstd)
//
// Anything that fails to parse, or carries an unknown version, is treated as
// a cache miss by the reader.
const (
	envelopeVersion   byte = 1
	envelopeHeaderLen int  = 30

	flagNegative   byte = 1 << 0
	flagCompressed byte = 1 << 1

	// maxDecodedPayload bounds decompression of hostile or corrupt data.
	maxDecodedPayload = 256 << 20
)

var (
	errEnvelopeShort   = errors.New("cache: envelope too short")
	errEnvelopeVersion = errors.New("cache: unknown envelope version")
	errEnvelopeCorrupt = errors.New("cache: corrupt envelope")
)

type envelope struct {
	storedAt int64
	soft     int64
	hard     int64
	negative bool
	payload  []byte // decompressed
}

var (
	zEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
		return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
	})
	zDecoder = sync.OnceValues(func() (*zstd.Decoder, error) {
		return zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxDecodedPayload), zstd.WithDecoderConcurrency(0))
	})
)

// encodeEnvelope builds the shared-tier representation. Payloads larger than
// compressAbove bytes are zstd-compressed when that makes them smaller;
// compressAbove < 0 disables compression.
func encodeEnvelope(env envelope, compressAbove int) []byte {
	var flags byte
	if env.negative {
		flags |= flagNegative
	}
	payload := env.payload
	var rawLen uint32
	if compressAbove >= 0 && len(payload) > compressAbove && len(payload) <= maxDecodedPayload {
		if enc, err := zEncoder(); err == nil {
			c := enc.EncodeAll(payload, make([]byte, 0, len(payload)/2))
			if len(c) < len(payload) {
				rawLen = uint32(len(payload))
				payload = c
				flags |= flagCompressed
			}
		}
	}
	out := make([]byte, envelopeHeaderLen+len(payload))
	out[0] = envelopeVersion
	out[1] = flags
	binary.BigEndian.PutUint64(out[2:], uint64(env.storedAt))
	binary.BigEndian.PutUint64(out[10:], uint64(env.soft))
	binary.BigEndian.PutUint64(out[18:], uint64(env.hard))
	binary.BigEndian.PutUint32(out[26:], rawLen)
	copy(out[envelopeHeaderLen:], payload)
	return out
}

func decodeEnvelope(b []byte) (envelope, error) {
	if len(b) < 1 {
		return envelope{}, errEnvelopeShort
	}
	if b[0] != envelopeVersion {
		return envelope{}, fmt.Errorf("%w: %d", errEnvelopeVersion, b[0])
	}
	if len(b) < envelopeHeaderLen {
		return envelope{}, errEnvelopeShort
	}
	flags := b[1]
	if flags&^(flagNegative|flagCompressed) != 0 {
		return envelope{}, fmt.Errorf("%w: unknown flags %#x", errEnvelopeCorrupt, flags)
	}
	env := envelope{
		storedAt: int64(binary.BigEndian.Uint64(b[2:])),
		soft:     int64(binary.BigEndian.Uint64(b[10:])),
		hard:     int64(binary.BigEndian.Uint64(b[18:])),
		negative: flags&flagNegative != 0,
	}
	if env.soft < 0 || env.hard < 0 {
		return envelope{}, fmt.Errorf("%w: negative durations", errEnvelopeCorrupt)
	}
	rawLen := binary.BigEndian.Uint32(b[26:])
	payload := b[envelopeHeaderLen:]
	if flags&flagCompressed != 0 {
		if rawLen == 0 || rawLen > maxDecodedPayload {
			return envelope{}, fmt.Errorf("%w: bad raw length %d", errEnvelopeCorrupt, rawLen)
		}
		dec, err := zDecoder()
		if err != nil {
			return envelope{}, err
		}
		out, err := dec.DecodeAll(payload, make([]byte, 0, rawLen))
		if err != nil {
			return envelope{}, fmt.Errorf("%w: %w", errEnvelopeCorrupt, err)
		}
		if uint32(len(out)) != rawLen {
			return envelope{}, fmt.Errorf("%w: length mismatch", errEnvelopeCorrupt)
		}
		payload = out
	} else if rawLen != 0 {
		return envelope{}, fmt.Errorf("%w: raw length on uncompressed payload", errEnvelopeCorrupt)
	}
	env.payload = payload
	return env, nil
}
