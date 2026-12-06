// Package v1 serves the frozen, byte-compatible v1 API with hand-written
// handlers on a net/http ServeMux:
//
//	GET /v1/global/emotes/{services}
//	GET /v1/channel/{channel}/emotes/{services}
//	GET /v1/channel/{channel}/emotes/{services}/proxy?emote=&size=
//	GET /v1/channel/{channel}/id
//
// Response bodies, error messages and the precedence of validation checks
// reproduce the previous (Fiber) implementation. Emote bodies are assembled
// from pre-encoded per-set fragments and served precompressed from the
// assembled-response cache; nothing is marshalled per request.
package v1

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apiutil"
	"github.com/adiq/temotes/internal/httpx"
	"github.com/adiq/temotes/internal/service"
)

// Patterns are the ServeMux patterns v1 registers.
var Patterns = []string{
	"GET /v1/global/emotes/{services}",
	"GET /v1/channel/{channel}/emotes/{services}",
	"GET /v1/channel/{channel}/emotes/{services}/proxy",
	"GET /v1/channel/{channel}/id",
}

// Handler serves v1.
type Handler struct {
	svc *service.Service
	rc  *service.ResponseCache
	enc service.EncoderID
	hdr apiutil.CacheHeaders
	log *slog.Logger
}

// New builds the v1 handlers. The service must have the v1 encoder
// (Encoder) registered.
func New(svc *service.Service, rc *service.ResponseCache, hdr apiutil.CacheHeaders, log *slog.Logger) (*Handler, error) {
	enc, ok := svc.EncoderID(EncoderName)
	if !ok {
		return nil, errors.New("v1: the service has no " + EncoderName + " encoder registered")
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Handler{svc: svc, rc: rc, enc: enc, hdr: hdr, log: log}, nil
}

// Register adds the v1 routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc(Patterns[0], h.globalEmotes)
	mux.HandleFunc(Patterns[1], h.channelEmotes)
	mux.HandleFunc(Patterns[2], h.proxy)
	mux.HandleFunc(Patterns[3], h.identifiers)
}

// v1 error messages (exact strings).
const (
	msgUserNotFound  = "User not found"
	msgEmoteRequired = "emote is required"
	msgInvalidSize   = "invalid size"
	msgEmoteNotFound = "emote not found"
	msgInternal      = "Internal Server Error"
)

func writeError(w http.ResponseWriter, status int, msg, cacheControl string) {
	w.Header().Set("Cache-Control", cacheControl)
	httpx.WriteError(w, status, msg)
}

func (h *Handler) globalEmotes(w http.ResponseWriter, r *http.Request) {
	provs, n, msg := ParseServices(r.PathValue("services"))
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg, apiutil.NoStore)
		return
	}
	h.serveList(w, r, service.GlobalScope(), provs[:n])
}

func (h *Handler) channelEmotes(w http.ResponseWriter, r *http.Request) {
	// v1 resolved the channel before validating services.
	scope, ok := h.channelScope(w, r)
	if !ok {
		return
	}
	provs, n, msg := ParseServices(r.PathValue("services"))
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg, apiutil.NoStore)
		return
	}
	h.serveList(w, r, scope, provs[:n])
}

// channelScope applies the v1 rule: a numeric, non-zero channel is used as
// the channel id without asking Twitch; anything else is resolved as a
// login (404 "User not found" when that fails).
func (h *Handler) channelScope(w http.ResponseWriter, r *http.Request) (service.Scope, bool) {
	ch := r.PathValue("channel")
	if id, ok := service.ParseLegacyID(ch); ok {
		return service.ChannelScope(emote.ChannelRef{Platform: emote.PlatformTwitch, ID: id}), true
	}
	u, err := h.svc.ResolveChannel(r.Context(), ch)
	if err != nil {
		h.userError(w, r, err)
		return service.Scope{}, false
	}
	return service.ChannelScope(u.Ref()), true
}

// userError answers a failed channel resolution. v1 answered every failure
// (including Twitch outages) with 404 "User not found"; the status and body
// are kept, but only a genuine not-found may be cached.
func (h *Handler) userError(w http.ResponseWriter, r *http.Request, err error) {
	cc := h.hdr.NotFound
	if !service.IsNotFound(err) {
		cc = apiutil.NoStore
		if r.Context().Err() == nil {
			h.log.WarnContext(r.Context(), "v1: channel resolution failed", "err", err)
		}
	}
	writeError(w, http.StatusNotFound, msgUserNotFound, cc)
}

func (h *Handler) serveList(w http.ResponseWriter, r *http.Request, scope service.Scope, provs []emote.Provider) {
	ctx := r.Context()
	res, err := h.svc.Emotes(ctx, scope, provs)
	if err != nil {
		h.internalError(w, r, err)
		return
	}
	// The v1 body depends only on the sets' content: a missing provider
	// contributes nothing whatever the reason, so statuses are not part of
	// the key.
	key := service.KeyFor(EncoderName, 0, scope, 0, &res)
	key.Status = [service.MaxProviders]service.Status{}
	resp, err := h.rc.Get(ctx, key, func() []byte { return h.assemble(&res) })
	if err != nil {
		h.internalError(w, r, err)
		return
	}
	cc := h.hdr.Global
	if scope.IsChannel() {
		cc = h.hdr.Channel
	}
	if res.Degraded() {
		cc = h.hdr.Degraded
	}
	httpx.WritePrecompressed(w, r, http.StatusOK, httpx.ContentTypeJSON, resp.Variants, resp.ETag, cc)
}

// assemble joins the providers' v1 fragments into a JSON array. An empty
// result is [] (v1 could emit null for an all-empty global list).
func (h *Handler) assemble(res *service.Result) []byte {
	size := 2
	for i := 0; i < res.Len(); i++ {
		if s := res.At(i).Set; s != nil {
			size += len(s.Fragment(h.enc)) + 1
		}
	}
	b := make([]byte, 0, size)
	b = append(b, '[')
	for i := 0; i < res.Len(); i++ {
		s := res.At(i).Set
		if s == nil {
			continue
		}
		f := s.Fragment(h.enc)
		if len(f) == 0 {
			continue
		}
		if len(b) > 1 {
			b = append(b, ',')
		}
		b = append(b, f...)
	}
	return append(b, ']')
}

func (h *Handler) internalError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		return // client went away
	}
	h.log.ErrorContext(r.Context(), "v1: request failed", "err", err)
	writeError(w, http.StatusInternalServerError, msgInternal, apiutil.NoStore)
}

// proxy redirects to one emote image. Checks run in the v1 order: emote,
// size, channel, services.
func (h *Handler) proxy(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	code := q.Get("emote")
	if code == "" {
		writeError(w, http.StatusBadRequest, msgEmoteRequired, apiutil.NoStore)
		return
	}
	size := q.Get("size")
	switch size {
	case "", "1x", "2x", "3x", "4x":
	default:
		writeError(w, http.StatusBadRequest, msgInvalidSize, apiutil.NoStore)
		return
	}
	scope, ok := h.channelScope(w, r)
	if !ok {
		return
	}
	provs, n, msg := ParseServices(r.PathValue("services"))
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg, apiutil.NoStore)
		return
	}
	res, err := h.svc.Emotes(r.Context(), scope, provs[:n])
	if err != nil {
		h.internalError(w, r, err)
		return
	}
	for i := 0; i < res.Len(); i++ {
		s := res.At(i).Set
		if s == nil {
			continue
		}
		e, ok := s.Lookup(code)
		if !ok {
			continue
		}
		var u string
		if size != "" {
			u, ok = URLFor(e, size)
		} else {
			u, ok = LargestURL(e)
		}
		if !ok || u == "" {
			continue // like v1: try the next provider
		}
		hd := w.Header()
		hd.Set("Cache-Control", h.hdr.Proxy)
		hd.Set("Location", u)
		hd.Set("Content-Length", "0")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	writeError(w, http.StatusNotFound, msgEmoteNotFound, apiutil.NoStore)
}

// identifiers serves /v1/channel/{channel}/id. Unlike the emote routes it
// always asks Twitch (numeric input is looked up as an id).
func (h *Handler) identifiers(w http.ResponseWriter, r *http.Request) {
	u, err := h.svc.ResolveChannel(r.Context(), r.PathValue("channel"))
	if err != nil {
		h.userError(w, r, err)
		return
	}
	id, err := strconv.ParseInt(u.ID, 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, msgUserNotFound, apiutil.NoStore)
		return
	}
	body := appendID(make([]byte, 0, 96+len(u.Login)+len(u.DisplayName)+len(u.Avatar)), id, u)
	httpx.WriteJSONBytes(w, r, http.StatusOK, body, service.ETag(body), h.hdr.Identity)
}

// legacyServices are the v1 service names; "all" expands to them in this
// order. v1 is frozen: providers added later are not reachable through it.
var legacyServices = [...]struct {
	name string
	p    emote.Provider
}{{"twitch", emote.Twitch}, {"7tv", emote.SevenTV}, {"bttv", emote.BTTV}, {"ffz", emote.FFZ}}

// ParseServices parses the v1 {services} segment with the exact v1
// precedence: lower-case and split on "."; any repeated name ⇒ "Duplicate
// services specified"; "all" with anything else ⇒ "Cannot specify all and
// other services"; then, in order, the first unknown name ⇒ "Invalid
// service: <name>". msg is "" on success.
func ParseServices(raw string) (out [4]emote.Provider, n int, msg string) {
	s := raw
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' || c >= 0x80 {
			s = strings.ToLower(s)
			break
		}
	}
	var small [8]string
	segs := small[:0]
	if strings.Count(s, ".") < len(small) {
		for {
			seg, rest, more := strings.Cut(s, ".")
			segs = append(segs, seg)
			if !more {
				break
			}
			s = rest
		}
	} else {
		segs = strings.Split(s, ".")
	}

	if hasDuplicate(segs) {
		return out, 0, "Duplicate services specified"
	}
	for _, seg := range segs {
		if seg == "all" {
			if len(segs) > 1 {
				return out, 0, "Cannot specify all and other services"
			}
			for i, ls := range legacyServices {
				out[i] = ls.p
			}
			return out, len(legacyServices), ""
		}
	}
	for _, seg := range segs {
		found := false
		for _, ls := range legacyServices {
			if seg == ls.name {
				out[n] = ls.p
				n++
				found = true
				break
			}
		}
		if !found {
			return out, 0, "Invalid service: " + seg
		}
	}
	return out, n, ""
}

func hasDuplicate(segs []string) bool {
	if len(segs) <= 8 {
		for i := 1; i < len(segs); i++ {
			for j := 0; j < i; j++ {
				if segs[i] == segs[j] {
					return true
				}
			}
		}
		return false
	}
	seen := make(map[string]struct{}, len(segs))
	for _, s := range segs {
		if _, ok := seen[s]; ok {
			return true
		}
		seen[s] = struct{}{}
	}
	return false
}
