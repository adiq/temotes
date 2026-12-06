package httpx

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
)

// Content-coding names.
const (
	EncodingGzip     = "gzip"
	EncodingZstd     = "zstd"
	EncodingIdentity = "identity"
)

// DefaultMinCompressSize is the smallest body worth compressing.
const DefaultMinCompressSize = 1024

// CompressOptions configures NewCompressor. Zero values pick defaults.
type CompressOptions struct {
	// MinSize: bodies smaller than this are sent uncompressed.
	// Default DefaultMinCompressSize (1 KiB).
	MinSize int
	// Encodings in server preference order, used to break ties between
	// codings the client accepts with equal q. Allowed: "zstd", "gzip".
	// Default ["zstd", "gzip"].
	Encodings []string
	// GzipLevel for on-the-fly compression (1..9). Default 5.
	GzipLevel int
}

// Compressor negotiates and applies response compression and builds
// precompressed Variants. It owns its encoder pools (no package globals).
type Compressor struct {
	minSize   int
	encodings []string
	gzipPool  sync.Pool
	zstdPool  sync.Pool
	// zstdAll is a dedicated encoder for EncodeAll (safe for concurrent use).
	zstdAll *zstd.Encoder
	// gzipPrePool holds high-level writers for Precompress.
	gzipPrePool sync.Pool
}

const (
	zstdStreamWindow = 1 << 19 // 512 KiB: bounded memory per pooled encoder
	zstdPreWindow    = 1 << 22 // 4 MiB: within the 8 MiB browser limit (RFC 9659)
	gzipPreLevel     = 7
)

// NewCompressor validates opts and builds a Compressor.
func NewCompressor(opts CompressOptions) (*Compressor, error) {
	c := &Compressor{minSize: opts.MinSize}
	if c.minSize <= 0 {
		c.minSize = DefaultMinCompressSize
	}
	c.encodings = opts.Encodings
	if len(c.encodings) == 0 {
		c.encodings = []string{EncodingZstd, EncodingGzip}
	}
	for _, e := range c.encodings {
		if e != EncodingZstd && e != EncodingGzip {
			return nil, fmt.Errorf("httpx: unsupported encoding %q", e)
		}
	}
	level := opts.GzipLevel
	if level == 0 {
		level = 5
	}
	if level < gzip.BestSpeed || level > gzip.BestCompression {
		return nil, fmt.Errorf("httpx: gzip level %d out of range 1..9", level)
	}
	c.gzipPool.New = func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, level) // level validated above
		return w
	}
	c.gzipPrePool.New = func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzipPreLevel)
		return w
	}
	streamOpts := []zstd.EOption{
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(zstdStreamWindow),
		zstd.WithLowerEncoderMem(true),
	}
	probe, err := zstd.NewWriter(nil, streamOpts...)
	if err != nil {
		return nil, fmt.Errorf("httpx: zstd encoder: %w", err)
	}
	c.zstdPool.Put(probe)
	c.zstdPool.New = func() any {
		e, _ := zstd.NewWriter(nil, streamOpts...) // options validated by probe
		return e
	}
	c.zstdAll, err = zstd.NewWriter(nil,
		zstd.WithEncoderLevel(zstd.SpeedBetterCompression),
		zstd.WithWindowSize(zstdPreWindow),
	)
	if err != nil {
		return nil, fmt.Errorf("httpx: zstd encoder: %w", err)
	}
	return c, nil
}

// Variants is one response body in several content-codings. Identity is
// required; Gzip / Zstd are optional (nil = not available). Build with
// (*Compressor).Precompress and serve with WritePrecompressed. Treat the
// byte slices as immutable: they are shared across responses.
type Variants struct {
	Identity []byte
	Gzip     []byte
	Zstd     []byte
}

// Get returns the body for a coding ("" or "identity" = Identity).
func (v Variants) Get(enc string) []byte {
	switch enc {
	case EncodingGzip:
		return v.Gzip
	case EncodingZstd:
		return v.Zstd
	}
	return v.Identity
}

// Size is the total bytes held (for cache memory accounting).
func (v Variants) Size() int { return len(v.Identity) + len(v.Gzip) + len(v.Zstd) }

// Precompress encodes body with every configured coding at a high level
// (meant to run once per cache fill, not per request). Bodies below MinSize,
// and codings that would not shrink the body, are omitted. body is retained
// as Identity, not copied.
func (c *Compressor) Precompress(body []byte) Variants {
	v := Variants{Identity: body}
	if len(body) < c.minSize {
		return v
	}
	for _, enc := range c.encodings {
		var out []byte
		switch enc {
		case EncodingZstd:
			out = c.zstdAll.EncodeAll(body, make([]byte, 0, len(body)/4))
		case EncodingGzip:
			var buf bytes.Buffer
			buf.Grow(len(body) / 4)
			gw := c.gzipPrePool.Get().(*gzip.Writer)
			gw.Reset(&buf)
			_, err := gw.Write(body)
			if err == nil {
				err = gw.Close()
			}
			gw.Reset(io.Discard)
			c.gzipPrePool.Put(gw)
			if err != nil {
				continue
			}
			out = buf.Bytes()
		}
		if len(out) == 0 || len(out) >= len(body) {
			continue
		}
		out = out[:len(out):len(out)]
		if enc == EncodingZstd {
			v.Zstd = out
		} else {
			v.Gzip = out
		}
	}
	return v
}

// Negotiate picks the best of the compressor's codings acceptable per the
// Accept-Encoding header value, or "" for identity.
func (c *Compressor) Negotiate(acceptEncoding string) string {
	return negotiate(acceptEncoding, c.encodings)
}

// negotiate returns the offered coding with the highest q (> 0) in the
// Accept-Encoding header, ties broken by offered order; "" means identity.
// "x-gzip" counts as gzip and "*" covers codings not listed explicitly.
func negotiate(header string, offered []string) string {
	if header == "" || len(offered) == 0 {
		return ""
	}
	best, bestQ := "", 0.0
	for _, enc := range offered {
		q := acceptQ(header, enc)
		if q > bestQ {
			best, bestQ = enc, q
		}
	}
	return best
}

// acceptQ returns the q-value header assigns to coding.
func acceptQ(header, coding string) float64 {
	explicit, star := -1.0, -1.0
	for header != "" {
		var item string
		item, header, _ = strings.Cut(header, ",")
		name, params, _ := strings.Cut(item, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "x-gzip" {
			name = EncodingGzip
		}
		if name != coding && name != "*" {
			continue
		}
		q := 1.0
		for params != "" {
			var p string
			p, params, _ = strings.Cut(params, ";")
			k, val, _ := strings.Cut(p, "=")
			if strings.EqualFold(strings.TrimSpace(k), "q") {
				f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
				if err != nil || f < 0 || f > 1 {
					f = 0
				}
				q = f
			}
		}
		if name == "*" {
			star = max(star, q)
		} else {
			explicit = max(explicit, q)
		}
	}
	if explicit >= 0 {
		return explicit
	}
	if star >= 0 {
		return star
	}
	return 0
}

// Middleware compresses eligible responses on the fly: the client accepts
// a configured coding; status is not 1xx/204/206/304; no Content-Encoding is
// set yet (so WritePrecompressed output passes through untouched); no
// Content-Range; Cache-Control lacks no-transform; the media type is
// textual (text/*, JSON, XML, JavaScript, YAML, SVG); and the body is at
// least MinSize bytes. Eligible responses always get Vary: Accept-Encoding.
// A strong ETag is weakened when the body is compressed.
func (c *Compressor) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &compressWriter{
			ResponseWriter: w,
			c:              c,
			enc:            c.Negotiate(r.Header.Get("Accept-Encoding")),
			head:           r.Method == http.MethodHead,
		}
		next.ServeHTTP(cw, r)
		// Deliberately not deferred: if next panics, buffered output must
		// be dropped so Recover can still send a clean 500.
		cw.finish()
	})
}

type compressWriter struct {
	http.ResponseWriter
	c    *Compressor
	enc  string // negotiated coding, "" if none
	head bool

	status      int
	wroteHeader bool // handler sent its final status
	decided     bool
	compressing bool
	buf         []byte
	encoder     io.WriteCloser
	gz          *gzip.Writer
	zs          *zstd.Encoder
}

func (w *compressWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	if code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code) // informational
		return
	}
	w.status = code
	w.wroteHeader = true

	h := w.Header()
	if !compressible(code, h) {
		w.passthrough()
		return
	}
	addVary(h, "Accept-Encoding")
	if w.enc == "" {
		w.passthrough()
		return
	}
	if cl := h.Get("Content-Length"); cl != "" {
		if n, err := strconv.ParseInt(cl, 10, 64); err == nil && n < int64(w.c.minSize) {
			w.passthrough()
			return
		}
		w.startCompress()
	}
	// Otherwise: buffer until MinSize bytes or the handler finishes.
}

func (w *compressWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		if w.Header().Get("Content-Type") == "" && len(p) > 0 {
			w.Header().Set("Content-Type", http.DetectContentType(p))
		}
		w.WriteHeader(http.StatusOK)
	}
	if w.decided {
		if !w.compressing {
			return w.ResponseWriter.Write(p)
		}
		if w.head {
			return len(p), nil
		}
		return w.encoder.Write(p)
	}
	w.buf = append(w.buf, p...)
	if len(w.buf) >= w.c.minSize {
		w.startCompress()
		if err := w.flushBuf(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (w *compressWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if !w.decided {
		w.startCompress() // streaming: compress even if small so far
		_ = w.flushBuf()
	}
	if w.compressing && w.gz != nil {
		_ = w.gz.Flush()
	} else if w.compressing && w.zs != nil {
		_ = w.zs.Flush()
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *compressWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *compressWriter) passthrough() {
	w.decided = true
	w.ResponseWriter.WriteHeader(w.status)
}

func (w *compressWriter) startCompress() {
	w.decided = true
	w.compressing = true
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Content-Encoding", w.enc)
	if et := h.Get("Etag"); et != "" && !strings.HasPrefix(et, "W/") {
		h.Set("Etag", "W/"+et)
	}
	w.ResponseWriter.WriteHeader(w.status)
	if w.head {
		return
	}
	switch w.enc {
	case EncodingGzip:
		w.gz = w.c.gzipPool.Get().(*gzip.Writer)
		w.gz.Reset(w.ResponseWriter)
		w.encoder = w.gz
	case EncodingZstd:
		w.zs = w.c.zstdPool.Get().(*zstd.Encoder)
		w.zs.Reset(w.ResponseWriter)
		w.encoder = w.zs
	}
}

func (w *compressWriter) flushBuf() error {
	if len(w.buf) == 0 {
		return nil
	}
	b := w.buf
	w.buf = nil
	var err error
	switch {
	case w.compressing && w.head:
	case w.compressing:
		_, err = w.encoder.Write(b)
	default:
		_, err = w.ResponseWriter.Write(b)
	}
	return err
}

func (w *compressWriter) finish() {
	if !w.wroteHeader {
		return // handler wrote nothing; net/http sends its default 200
	}
	if !w.decided {
		// Body ended below MinSize: send it as is, with its length.
		w.Header().Set("Content-Length", strconv.Itoa(len(w.buf)))
		w.passthrough()
	}
	_ = w.flushBuf()
	if w.encoder != nil {
		_ = w.encoder.Close()
	}
	if w.gz != nil {
		w.gz.Reset(io.Discard)
		w.c.gzipPool.Put(w.gz)
		w.gz = nil
	}
	if w.zs != nil {
		w.zs.Reset(io.Discard)
		w.c.zstdPool.Put(w.zs)
		w.zs = nil
	}
	w.encoder = nil
}

func compressible(status int, h http.Header) bool {
	switch {
	case status < 200, status == http.StatusNoContent, status == http.StatusPartialContent,
		status == http.StatusNotModified:
		return false
	case h.Get("Content-Encoding") != "", h.Get("Content-Range") != "":
		return false
	case strings.Contains(strings.ToLower(h.Get("Cache-Control")), "no-transform"):
		return false
	}
	return compressibleType(h.Get("Content-Type"))
}

func compressibleType(ct string) bool {
	mt, _, _ := strings.Cut(ct, ";")
	mt = strings.ToLower(strings.TrimSpace(mt))
	switch {
	case mt == "":
		return false
	case strings.HasPrefix(mt, "text/"):
		return true
	case strings.HasSuffix(mt, "+json"), strings.HasSuffix(mt, "+xml"), strings.HasSuffix(mt, "+yaml"):
		return true
	}
	switch mt {
	case "application/json", "application/javascript", "application/xml", "application/yaml",
		"application/x-yaml", "application/x-ndjson", "image/svg+xml", "application/cbor":
		return true
	}
	return false
}

// addVary appends value to the Vary header unless already listed.
func addVary(h http.Header, value string) {
	for _, line := range h.Values("Vary") {
		for _, v := range strings.Split(line, ",") {
			v = strings.TrimSpace(v)
			if v == "*" || strings.EqualFold(v, value) {
				return
			}
		}
	}
	h.Add("Vary", value)
}
