package v2

// The types below exist to document the response bodies in the OpenAPI
// document. Responses are never marshalled from them: bodies are assembled
// from pre-encoded fragments (see Encode). Tests validate real responses
// against the generated schemas so the two cannot drift apart.

// Image is one directly fetchable rendition of an emote.
type Image struct {
	Scale    int    `json:"scale" enum:"1,2,3,4" doc:"Nominal size multiplier. Twitch's largest size (3.0, 112px) is reported as 4."`
	Format   string `json:"format" enum:"webp,avif,gif,png,unknown" doc:"Image container format. unknown: the provider does not report it (Kick, experimental); the image response's Content-Type is authoritative."`
	Animated bool   `json:"animated,omitempty" doc:"Whether this rendition is animated; omitted when false."`
	Theme    string `json:"theme,omitempty" enum:"light,dark" doc:"Background the rendition is designed for. Present on Twitch images only."`
	URL      string `json:"url" format:"uri" doc:"Image URL on the provider's CDN."`
	Width    int    `json:"width,omitempty" minimum:"1" doc:"Width in pixels, when the provider reports it."`
	Height   int    `json:"height,omitempty" minimum:"1" doc:"Height in pixels, when the provider reports it."`
}

// Emote is one emote.
type Emote struct {
	ID        string  `json:"id" doc:"The provider's own emote id."`
	Code      string  `json:"code" doc:"The text that triggers the emote in chat (case-sensitive)."`
	Provider  string  `json:"provider" doc:"Provider the emote comes from."`
	Animated  bool    `json:"animated,omitempty" doc:"Whether the emote is animated; omitted when false. A property of the emote, independent of the image selection."`
	ZeroWidth bool    `json:"zero_width,omitempty" doc:"Whether clients overlay the emote on the previous one; omitted when false."`
	Images    []Image `json:"images" doc:"The selected renditions (by default one format, at most one image per scale), ordered by scale, then format (webp, avif, gif, png, unknown), static before animated. Kick emotes (experimental) have exactly one image: scale 1, format unknown, no dimensions."`
}

// ProviderStatus reports one provider's contribution to a list.
type ProviderStatus struct {
	Name   string `json:"name" doc:"Provider name."`
	Status string `json:"status" enum:"ok,degraded,not_found,unavailable" doc:"ok: current data. degraded: stale data served because the provider is failing. not_found: the provider has no such channel. unavailable: the provider failed and nothing was cached."`
	Count  int    `json:"count" minimum:"0" doc:"Number of emotes from this provider in the response."`
}

// Channel is a resolved channel.
type Channel struct {
	ID          string `json:"id" doc:"Platform user id." example:"717013"`
	Login       string `json:"login" doc:"Login name (lower case); the channel slug on Kick." example:"adiq"`
	DisplayName string `json:"display_name" doc:"Display name." example:"adiQ"`
	Avatar      string `json:"avatar" doc:"Profile image URL."`
	Platform    string `json:"platform" enum:"twitch,kick" doc:"Streaming platform (kick is experimental)."`
}

// EmoteList is the body of the emote list routes.
type EmoteList struct {
	Channel   *Channel         `json:"channel,omitempty" doc:"The channel (channel routes only)."`
	Providers []ProviderStatus `json:"providers" doc:"Per-provider outcome, in requested order."`
	Emotes    []Emote          `json:"emotes" doc:"Emotes: providers in requested order, upstream order within a provider."`
}

// ProviderInfo names a provider.
type ProviderInfo struct {
	Name string `json:"name" doc:"Provider name as used in {providers}."`
	// Experimental is set for providers outside "all".
	Experimental bool `json:"experimental,omitempty" doc:"Present (true) for experimental providers: they are excluded from all and served only when named or with all-experimental. kick: Experimental: relies on an undocumented Kick endpoint; it may break or be removed without notice."`
}

// ProviderList is the body of /v2/providers.
type ProviderList struct {
	Providers []ProviderInfo `json:"providers" doc:"Providers in canonical order (the order of \"all-experimental\"; \"all\" is the same without the experimental ones)."`
}
