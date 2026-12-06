// Package v2 serves the v2 API with huma v2 on a net/http ServeMux. huma
// provides routing, parameter validation, RFC 9457 problem+json errors and
// the OpenAPI 3.1 document; the hot routes still write pre-encoded,
// precompressed bodies themselves (huma's func(huma.Context) body) while
// their typed schemas are attached to the operations by hand, so the
// document stays complete.
package v2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apiutil"
	"github.com/adiq/temotes/internal/httpx"
	"github.com/adiq/temotes/internal/service"
)

// Paths of the OpenAPI document.
const (
	OpenAPIJSONPath = "/v2/openapi.json"
	OpenAPIYAMLPath = "/v2/openapi.yaml"
)

// DegradedHeader is set to "true" on lists where a provider is degraded or
// unavailable.
const DegradedHeader = "X-Temotes-Degraded"

// DefaultProviders is the canonical provider order used when no service is
// given (OpenAPI generation).
var DefaultProviders = []emote.Provider{emote.Twitch, emote.SevenTV, emote.BTTV, emote.FFZ}

// Deps are the v2 dependencies.
type Deps struct {
	// Service may be nil only to generate the OpenAPI document.
	Service   *service.Service
	Responses *service.ResponseCache
	Headers   apiutil.CacheHeaders
	Logger    *slog.Logger
	// Version is the API document version (the build version).
	Version string
	// ServerURL is the public base URL listed in the document ("" = none).
	ServerURL string
}

type handler struct {
	svc       *service.Service
	rc        *service.ResponseCache
	enc       service.EncoderID
	hdr       apiutil.CacheHeaders
	log       *slog.Logger
	providers []emote.Provider
	provBody  []byte
}

// Register adds the v2 routes and the OpenAPI document to mux and returns
// the huma API.
func Register(mux *http.ServeMux, d Deps) (huma.API, error) {
	h := &handler{svc: d.Service, rc: d.Responses, hdr: d.Headers, log: d.Logger, providers: DefaultProviders}
	if h.log == nil {
		h.log = slog.New(slog.DiscardHandler)
	}
	if h.svc != nil {
		enc, ok := h.svc.EncoderID(EncoderName)
		if !ok {
			return nil, errors.New("v2: the service has no " + EncoderName + " encoder registered")
		}
		if d.Responses == nil {
			return nil, errors.New("v2: Responses is required")
		}
		h.enc = enc
		h.providers = h.svc.Registry().Names()
	}
	h.provBody = providerListBody(h.providers)

	api := humago.New(mux, newConfig(d))
	api.UseMiddleware(cacheControlMiddleware)
	h.register(api)

	if err := serveDocument(mux, api); err != nil {
		return nil, err
	}
	return api, nil
}

// OpenAPI builds the v2 document without serving anything.
func OpenAPI(d Deps) (*huma.OpenAPI, error) {
	d.Service = nil
	api, err := Register(http.NewServeMux(), d)
	if err != nil {
		return nil, err
	}
	return api.OpenAPI(), nil
}

func newConfig(d Deps) huma.Config {
	version := d.Version
	if version == "" {
		version = "dev"
	}
	cfg := huma.DefaultConfig("temotes API", version)
	cfg.Info.Description = "Aggregated Twitch chat emotes from Twitch, 7TV, BetterTTV and FrankerFaceZ.\n\n" +
		"Emote lists report a per-provider status; a failing provider never fails a request. " +
		"Boolean fields are omitted when false. Errors are RFC 9457 problem+json documents."
	// No $schema links in bodies and no lazily built (racy) spec routes:
	// the document is generated once and served by serveDocument.
	cfg.CreateHooks = nil
	cfg.OpenAPIPath = ""
	cfg.DocsPath = ""
	cfg.SchemasPath = ""
	if d.ServerURL != "" {
		cfg.Servers = []*huma.Server{{URL: d.ServerURL}}
	}
	cfg.Tags = []*huma.Tag{
		{Name: "Emotes", Description: "Emote lists and image redirects."},
		{Name: "Channels", Description: "Channel resolution."},
		{Name: "Meta", Description: "Service metadata."},
	}
	return cfg
}

// serveDocument renders the document once (after every operation is
// registered) and serves it as JSON and YAML.
func serveDocument(mux *http.ServeMux, api huma.API) error {
	js, err := json.Marshal(api.OpenAPI())
	if err != nil {
		return fmt.Errorf("v2: render OpenAPI JSON: %w", err)
	}
	ym, err := api.OpenAPI().YAML()
	if err != nil {
		return fmt.Errorf("v2: render OpenAPI YAML: %w", err)
	}
	for path, doc := range map[string]struct {
		body []byte
		ct   string
	}{
		OpenAPIJSONPath: {js, "application/openapi+json"},
		OpenAPIYAMLPath: {ym, "application/openapi+yaml"},
	} {
		etag := service.ETag(doc.body)
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			httpx.WritePrecompressed(w, r, http.StatusOK, doc.ct, httpx.Variants{Identity: doc.body}, etag, "public, max-age=300")
		})
	}
	return nil
}

// cacheControlMiddleware makes every v2 response no-store unless the
// handler says otherwise (so huma's validation errors are not cached), and
// lets an error's Cache-Control replace that default instead of being
// appended to it.
func cacheControlMiddleware(ctx huma.Context, next func(huma.Context)) {
	ctx.SetHeader("Cache-Control", apiutil.NoStore)
	next(cacheCtlContext{ctx})
}

// humaCtx lets cacheCtlContext embed huma.Context (whose method set has a
// Context method, clashing with the default embedded field name).
type humaCtx = huma.Context

type cacheCtlContext struct{ humaCtx }

func (c cacheCtlContext) AppendHeader(name, value string) {
	if strings.EqualFold(name, "Cache-Control") {
		c.humaCtx.SetHeader(name, value)
		return
	}
	c.humaCtx.AppendHeader(name, value)
}

// Unwrap lets humago.Unwrap reach the adapter context.
func (c cacheCtlContext) Unwrap() huma.Context { return c.humaCtx }

// ---- inputs and outputs ---------------------------------------------------------

// ListFilters are the optional query parameters of the list routes. See
// select.go for the selection rules.
type ListFilters struct {
	Formats  []string `query:"formats" enum:"webp,avif,gif,png,all" doc:"Ordered format preference, comma-separated, no duplicates (e.g. avif,webp): each emote gets the first listed format it has, or its provider default when it has none of them. all (on its own) returns every format and both animation states instead. Default: the provider default format of each emote."`
	Theme    string   `query:"theme" enum:"light,dark,all" doc:"Background of Twitch images (other providers have no theme): dark (default) or light, falling back to the theme an emote has; all returns both."`
	Animated string   `query:"animated" enum:"true,false" doc:"Unset or true: the animated rendition when the emote has one, else the static one. false: static renditions only (emotes without one are omitted). With formats=all, unset returns both states and true keeps only the animated renditions of emotes that have them."`
	Scales   []int    `query:"scales" enum:"1,2,3,4" doc:"Keep only these scales (comma-separated); emotes left without an image are omitted. Default: every scale."`
}

const providersDoc = "Providers, comma- or dot-separated (e.g. `7tv,bttv`), or `all` for every provider in canonical order. Case-insensitive; duplicates are rejected."

// selectionDoc describes the image selection of the list routes.
const selectionDoc = "\n\n" +
	"**Images.** By default each emote lists one format and at most one image per scale:\n\n" +
	"- *Animation*: the animated rendition when the emote has one, else the static one (`animated=false`: static only).\n" +
	"- *Format*: the provider default, i.e. the format of the emote's first image (in the documented image order: scale, then webp, avif, gif, png, static before animated) " +
	"with the wanted animation state. Today: 7TV webp; BetterTTV its only format; FrankerFaceZ png, or webp for animated emotes; Twitch png, or gif for animated emotes.\n" +
	"- `formats` is an ordered preference: each emote gets the first listed format it has, else its provider default. " +
	"The chosen format wins over the animation preference: within it the wanted animation state is used when available, else whatever the format has " +
	"(e.g. `formats=png` on an animated Twitch emote returns the static png).\n" +
	"- `formats=all` returns every format and both animation states (still subject to `animated`, `theme` and `scales` when given).\n" +
	"- *Theme* (Twitch images only): `dark` by default, or `theme=light` (an emote lacking the wanted theme keeps the one it has); `theme=all` for both.\n" +
	"- `scales` keeps only the given scales (default: all).\n\n" +
	"`scales` and `animated=false` are hard filters: an emote left without an image is omitted (and not counted). " +
	"The emote-level `animated` and `zero_width` flags describe the emote and do not depend on these parameters. " +
	"Boolean fields (`animated`, `zero_width`) are omitted when false."

type globalListInput struct {
	Providers string `path:"providers" doc:"Providers, comma- or dot-separated, or all." example:"all"`
	ListFilters
}

type channelListInput struct {
	Channel   string `path:"channel" doc:"Twitch login or numeric user id." example:"adiq"`
	Providers string `path:"providers" doc:"Providers, comma- or dot-separated, or all." example:"7tv,bttv"`
	ListFilters
}

// Platforms are the streaming platforms of the channel route, in the order
// documented.
var Platforms = []emote.Platform{emote.PlatformTwitch}

type channelInput struct {
	// Platform is validated by the handler (an unknown platform is a 404,
	// not a 422); its enum is added to the document in register.
	Platform string `path:"platform" doc:"Streaming platform."`
	Channel  string `path:"channel" doc:"Login or numeric user id on the platform." example:"adiq"`
}

// ImageQuery are the optional query parameters of the image routes.
type ImageQuery struct {
	Scale    int    `query:"scale" minimum:"1" maximum:"4" doc:"Scale to return (1-4). Default: the largest available."`
	Format   string `query:"format" enum:"webp,avif,gif,png" doc:"Format to return (404 when the emote does not have it). Default: the provider default, i.e. the format of the emote's first rendition with the wanted animation state."`
	Theme    string `query:"theme" enum:"light,dark" default:"dark" doc:"Preferred background for Twitch images (an emote lacking it keeps the theme it has)."`
	Animated bool   `query:"animated" default:"true" doc:"true: the animated rendition when the emote has one; false: a static rendition only."`
}

type globalImageInput struct {
	Providers string `path:"providers" doc:"Providers to search, in order." example:"all"`
	Code      string `path:"code" doc:"Emote code (case-sensitive, URL-encoded)." example:"Kappa"`
	ImageQuery
}

type channelImageInput struct {
	Channel   string `path:"channel" doc:"Twitch login or numeric user id." example:"adiq"`
	Providers string `path:"providers" doc:"Providers to search, in order." example:"all"`
	Code      string `path:"code" doc:"Emote code (case-sensitive, URL-encoded)." example:"Bedge"`
	ImageQuery
}

type rawOutput struct {
	Body func(huma.Context)
}

type redirectOutput struct {
	Status       int
	Location     string `header:"Location" doc:"The image URL."`
	CacheControl string `header:"Cache-Control"`
}

// ---- registration ------------------------------------------------------------------

func (h *handler) register(api huma.API) {
	reg := api.OpenAPI().Components.Schemas
	listSchema := reg.Schema(reflect.TypeFor[EmoteList](), true, "EmoteList")
	chanSchema := reg.Schema(reflect.TypeFor[Channel](), true, "Channel")
	provSchema := reg.Schema(reflect.TypeFor[ProviderList](), true, "ProviderList")
	names := make([]any, len(h.providers))
	for i, p := range h.providers {
		names[i] = string(p)
	}
	for _, n := range []string{"Emote", "ProviderStatus", "ProviderInfo"} {
		if s := reg.Map()[n]; s != nil {
			for _, prop := range []string{"provider", "name"} {
				if ps := s.Properties[prop]; ps != nil {
					ps.Enum = names
				}
			}
		}
	}

	str := &huma.Schema{Type: huma.TypeString}
	jsonResp := func(desc string, schema *huma.Schema, list bool) map[string]*huma.Response {
		hdrs := map[string]*huma.Param{
			"ETag":          {Description: "Strong content hash (weak when the body is compressed).", Schema: str},
			"Cache-Control": {Description: "Caching policy for CDNs and browsers.", Schema: str},
		}
		if list {
			hdrs[DegradedHeader] = &huma.Param{Description: "Present (\"true\") when a provider is degraded or unavailable; such responses are cacheable only briefly.", Schema: str}
		}
		return map[string]*huma.Response{
			"200": {Description: desc, Headers: hdrs, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}},
			"304": {Description: "Not Modified (If-None-Match matched the ETag)."},
		}
	}

	huma.Register(api, huma.Operation{
		OperationID: "list-providers",
		Method:      http.MethodGet,
		Path:        "/v2/providers",
		Summary:     "List providers",
		Tags:        []string{"Meta"},
		Responses:   jsonResp("Providers in canonical order.", provSchema, false),
	}, h.listProviders)

	huma.Register(api, huma.Operation{
		OperationID: "list-global-emotes",
		Method:      http.MethodGet,
		Path:        "/v2/global/emotes/{providers}",
		Summary:     "List global emotes",
		Description: "Global emotes of the given providers. " + providersDoc + selectionDoc,
		Tags:        []string{"Emotes"},
		Errors:      []int{http.StatusBadRequest, http.StatusUnprocessableEntity},
		Responses:   jsonResp("Emote list.", listSchema, true),
	}, h.globalEmotes)

	huma.Register(api, huma.Operation{
		OperationID: "list-channel-emotes",
		Method:      http.MethodGet,
		Path:        "/v2/channels/{channel}/emotes/{providers}",
		Summary:     "List channel emotes",
		Description: "Emotes active in a channel. " + providersDoc + selectionDoc,
		Tags:        []string{"Emotes"},
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
		Responses:   jsonResp("Emote list.", listSchema, true),
	}, h.channelEmotes)

	huma.Register(api, huma.Operation{
		OperationID: "get-channel",
		Method:      http.MethodGet,
		Path:        "/v2/channels/{platform}/{channel}",
		Summary:     "Resolve a channel",
		Description: "Looks a channel up on a streaming platform by login or numeric id. Only `twitch` is supported; an unknown platform is a 404.",
		Tags:        []string{"Channels"},
		Errors:      []int{http.StatusNotFound, http.StatusServiceUnavailable},
		Responses:   jsonResp("The channel.", chanSchema, false),
	}, h.channel)
	// Document {platform} as an enum without letting huma validate it (an
	// unknown platform is a 404 from the handler, not a 422): the
	// documented parameter gets its own copy of the schema.
	if pi := api.OpenAPI().Paths["/v2/channels/{platform}/{channel}"]; pi != nil && pi.Get != nil {
		for _, prm := range pi.Get.Parameters {
			if prm.Name == "platform" && prm.Schema != nil {
				sc := *prm.Schema
				sc.Enum = make([]any, len(Platforms))
				for i, p := range Platforms {
					sc.Enum[i] = string(p)
				}
				prm.Schema = &sc
			}
		}
	}

	imageDesc := "Redirects (307) to the best matching image of the first provider, in the given order, that has an emote with this exact code."
	huma.Register(api, huma.Operation{
		OperationID:   "get-global-emote-image",
		Method:        http.MethodGet,
		Path:          "/v2/global/emotes/{providers}/{code}/image",
		Summary:       "Redirect to a global emote image",
		Description:   imageDesc,
		Tags:          []string{"Emotes"},
		DefaultStatus: http.StatusTemporaryRedirect,
		Errors:        []int{http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity},
	}, h.globalImage)

	huma.Register(api, huma.Operation{
		OperationID:   "get-channel-emote-image",
		Method:        http.MethodGet,
		Path:          "/v2/channels/{channel}/emotes/{providers}/{code}/image",
		Summary:       "Redirect to a channel emote image",
		Description:   imageDesc,
		Tags:          []string{"Emotes"},
		DefaultStatus: http.StatusTemporaryRedirect,
		Errors:        []int{http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
	}, h.channelImage)
}

// ---- handlers ------------------------------------------------------------------------

func providerListBody(ps []emote.Provider) []byte {
	b := []byte(`{"providers":[`)
	for i, p := range ps {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, `{"name":`...)
		b = apiutil.AppendString(b, string(p))
		b = append(b, '}')
	}
	return append(b, "]}"...)
}

func (h *handler) listProviders(context.Context, *struct{}) (*rawOutput, error) {
	body := h.provBody
	etag := service.ETag(body)
	return &rawOutput{Body: func(hc huma.Context) {
		r, w := humago.Unwrap(hc)
		httpx.WritePrecompressed(w, r, http.StatusOK, httpx.ContentTypeJSON, httpx.Variants{Identity: body}, etag, h.hdr.Global)
	}}, nil
}

func (h *handler) globalEmotes(ctx context.Context, in *globalListInput) (*rawOutput, error) {
	f, err := parseFilters(&in.ListFilters)
	if err != nil {
		return nil, err
	}
	return h.list(ctx, service.GlobalScope(), nil, in.Providers, f)
}

func (h *handler) channelEmotes(ctx context.Context, in *channelListInput) (*rawOutput, error) {
	f, err := parseFilters(&in.ListFilters)
	if err != nil {
		return nil, err
	}
	u, err := h.resolve(ctx, in.Channel)
	if err != nil {
		return nil, err
	}
	return h.list(ctx, service.ChannelScope(u.Ref()), &u, in.Providers, f)
}

func (h *handler) channel(ctx context.Context, in *channelInput) (*rawOutput, error) {
	if !slices.Contains(Platforms, emote.Platform(in.Platform)) {
		return nil, huma.Error404NotFound("unknown platform", &huma.ErrorDetail{Location: "path.platform", Value: in.Platform})
	}
	u, err := h.resolve(ctx, in.Channel)
	if err != nil {
		return nil, err
	}
	body := AppendChannel(make([]byte, 0, 128+len(u.Avatar)), &u)
	etag := service.ETag(body)
	return &rawOutput{Body: func(hc huma.Context) {
		r, w := humago.Unwrap(hc)
		httpx.WriteJSONBytes(w, r, http.StatusOK, body, etag, h.hdr.Identity)
	}}, nil
}

func (h *handler) resolve(ctx context.Context, channel string) (service.User, error) {
	u, err := h.svc.ResolveChannel(ctx, channel)
	switch {
	case err == nil:
		return u, nil
	case service.IsNotFound(err):
		return u, huma.ErrorWithHeaders(
			huma.Error404NotFound("channel not found", &huma.ErrorDetail{Location: "path.channel", Value: channel}),
			http.Header{"Cache-Control": {h.hdr.NotFound}})
	case ctx.Err() != nil:
		return u, ctx.Err()
	default:
		h.log.WarnContext(ctx, "v2: channel resolution failed", "err", err)
		return u, huma.Error503ServiceUnavailable("channel lookup is temporarily unavailable")
	}
}

func (h *handler) list(ctx context.Context, scope service.Scope, u *service.User, rawProviders string, f Filter) (*rawOutput, error) {
	provs, n, err := h.parseProviders(rawProviders)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Emotes(ctx, scope, provs[:n])
	if err != nil {
		return nil, err
	}
	var extra uint64
	if u != nil {
		extra = u.Hash()
	}
	key := service.KeyFor(EncoderName, f.Key(), scope, extra, &res)
	resp, err := h.rc.Get(ctx, key, func() []byte { return h.assemble(&res, u, f) })
	if err != nil {
		return nil, err
	}
	cc := h.hdr.Global
	if scope.IsChannel() {
		cc = h.hdr.Channel
	}
	degraded := res.Degraded()
	if degraded {
		cc = h.hdr.Degraded
	}
	return &rawOutput{Body: func(hc huma.Context) {
		r, w := humago.Unwrap(hc)
		if degraded {
			w.Header().Set(DegradedHeader, "true")
		}
		httpx.WritePrecompressed(w, r, http.StatusOK, httpx.ContentTypeJSON, resp.Variants, resp.ETag, cc)
	}}, nil
}

// assemble builds the list body. For the default view it splices the
// sets' pre-encoded fragments; with filters it encodes the selected emotes
// once (the result is cached by the caller).
func (h *handler) assemble(res *service.Result, u *service.User, f Filter) []byte {
	var filtered [service.MaxProviders][]byte
	var counts [service.MaxProviders]int
	size := 64
	for i := 0; i < res.Len(); i++ {
		s := res.At(i).Set
		if s == nil {
			continue
		}
		if f.IsZero() {
			filtered[i], counts[i] = s.Fragment(h.enc), s.Len()
		} else {
			es := f.Apply(s.Emotes())
			filtered[i], counts[i] = Encode(es), len(es)
		}
		size += len(filtered[i]) + 64
	}
	b := make([]byte, 0, size)
	b = append(b, '{')
	if u != nil {
		b = append(b, `"channel":`...)
		b = AppendChannel(b, u)
		b = append(b, ',')
	}
	b = append(b, `"providers":[`...)
	for i := 0; i < res.Len(); i++ {
		it := res.At(i)
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, `{"name":`...)
		b = apiutil.AppendString(b, string(it.Provider))
		b = append(b, `,"status":"`...)
		b = append(b, it.Status.String()...)
		b = append(b, `","count":`...)
		b = apiutil.AppendInt(b, int64(counts[i]))
		b = append(b, '}')
	}
	b = append(b, `],"emotes":[`...)
	first := true
	for i := 0; i < res.Len(); i++ {
		if len(filtered[i]) == 0 {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = append(b, filtered[i]...)
	}
	return append(b, "]}"...)
}

func (h *handler) globalImage(ctx context.Context, in *globalImageInput) (*redirectOutput, error) {
	return h.image(ctx, service.GlobalScope(), in.Providers, in.Code, &in.ImageQuery)
}

func (h *handler) channelImage(ctx context.Context, in *channelImageInput) (*redirectOutput, error) {
	u, err := h.resolve(ctx, in.Channel)
	if err != nil {
		return nil, err
	}
	return h.image(ctx, service.ChannelScope(u.Ref()), in.Providers, in.Code, &in.ImageQuery)
}

func (h *handler) image(ctx context.Context, scope service.Scope, rawProviders, code string, q *ImageQuery) (*redirectOutput, error) {
	provs, n, err := h.parseProviders(rawProviders)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Emotes(ctx, scope, provs[:n])
	if err != nil {
		return nil, err
	}
	pref := ImagePref{Scale: q.Scale, Format: emote.Format(q.Format), Theme: emote.Theme(q.Theme), Animated: q.Animated}
	emoteFound := false
	for i := 0; i < res.Len(); i++ {
		s := res.At(i).Set
		if s == nil {
			continue
		}
		e, ok := s.Lookup(code)
		if !ok {
			continue
		}
		emoteFound = true
		if im, ok := SelectImage(e, pref); ok {
			return &redirectOutput{Status: http.StatusTemporaryRedirect, Location: im.URL, CacheControl: h.hdr.Proxy}, nil
		}
	}
	if emoteFound {
		return nil, huma.Error404NotFound("no image of this emote matches the requested scale, format and animation")
	}
	return nil, huma.Error404NotFound("emote not found", &huma.ErrorDetail{Location: "path.code", Value: code})
}

// parseProviders parses {providers}: names separated by commas or dots
// (case-insensitive), or "all".
func (h *handler) parseProviders(raw string) (out [service.MaxProviders]emote.Provider, n int, err error) {
	bad := func(msg string) error {
		return huma.Error400BadRequest("invalid providers", &huma.ErrorDetail{Location: "path.providers", Message: msg, Value: raw})
	}
	s := strings.ToLower(raw)
	if s == "all" {
		n = copy(out[:], h.providers)
		return out, n, nil
	}
	for {
		i := strings.IndexAny(s, ",.")
		seg := s
		if i >= 0 {
			seg = s[:i]
		}
		switch {
		case seg == "":
			return out, 0, bad("empty provider name")
		case seg == "all":
			return out, 0, bad("all cannot be combined with other providers")
		}
		p, ok := h.lookup(seg)
		if !ok {
			return out, 0, bad("unknown provider " + seg + " (see /v2/providers)")
		}
		for _, q := range out[:n] {
			if q == p {
				return out, 0, bad("duplicate provider " + seg)
			}
		}
		out[n] = p
		n++
		if i < 0 {
			break
		}
		s = s[i+1:]
	}
	return out, n, nil
}

func (h *handler) lookup(name string) (emote.Provider, bool) {
	for _, p := range h.providers {
		if string(p) == name {
			return p, true
		}
	}
	return "", false
}

func parseFilters(in *ListFilters) (Filter, error) {
	var f Filter
	invalid := func(loc, msg string, v any) error {
		return huma.Error422UnprocessableEntity("validation failed", &huma.ErrorDetail{Location: loc, Message: msg, Value: v})
	}
	for _, s := range in.Formats {
		s = strings.ToLower(s)
		if s == "all" {
			if len(in.Formats) > 1 {
				return f, invalid("query.formats", "all cannot be combined with other formats", in.Formats)
			}
			f.AllFormats = true
			continue
		}
		if !f.AddPref(emote.Format(s)) {
			return f, invalid("query.formats", "duplicate or unknown format "+s, in.Formats)
		}
	}
	switch in.Theme {
	case "light":
		f.Theme = ThemeLight
	case "all":
		f.Theme = ThemeAll
	}
	switch in.Animated {
	case "true":
		f.Animated = AnimatedTrue
	case "false":
		f.Animated = AnimatedFalse
	}
	for _, s := range in.Scales {
		if s < 1 || s > 4 {
			return f, invalid("query.scales", "scale must be 1-4", s)
		}
		f.Scales |= 1 << (s - 1)
	}
	return f.Canonical(), nil
}
