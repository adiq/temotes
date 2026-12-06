package v2_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/adiq/temotes/internal/httpapi/apitest"
)

func TestZZSnapshot(t *testing.T) {
	out := os.Getenv("SNAPSHOT_OUT")
	if out == "" {
		t.Skip()
	}
	e := apitest.New(t, apitest.Options{})
	var b strings.Builder
	for _, p := range []string{
		"/v2/global/emotes/all", "/v2/global/emotes/7tv,bttv", "/v2/global/emotes/all?formats=all", "/v2/global/emotes/all?formats=avif,png&scales=1,2",
		"/v2/global/emotes/all?theme=light&animated=false", "/v2/global/emotes/twitch,ffz?formats=gif",
		"/v2/channels/adiq/emotes/all", "/v2/channels/717013/emotes/7tv,bttv", "/v2/channels/twitchdev/emotes/all?formats=all",
		"/v2/channels/adiq/emotes/all?formats=webp", "/v2/channels/twitch/adiq", "/v2/channels/twitch/717013",
		"/v2/channels/adiq/emotes/all/Bedge/image", "/v2/channels/adiq/emotes/7tv/Bedge/image?scale=2&format=avif",
		"/v2/global/emotes/all/Kappa/image", "/v2/global/emotes/twitch/Kappa/image?theme=light",
		"/v2/channels/nosuchuser/emotes/all", "/v2/global/emotes/7tv,7tv", "/v2/channels/twitch/nosuchuser",
		"/v2/channels/adiq/emotes/bttv,7tv?scales=1",
	} {
		w := e.Get(t, p)
		fmt.Fprintf(&b, "== %s\n%d etag=%s cc=%s loc=%s deg=%s ct=%s\n%s\n", p, w.Code, w.Header().Get("ETag"), w.Header().Get("Cache-Control"), w.Header().Get("Location"), w.Header().Get("X-Temotes-Degraded"), w.Header().Get("Content-Type"), w.Body.String())
	}
	if err := os.WriteFile(out, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
