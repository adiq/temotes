package v1_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apitest"
)

// v1 is frozen and Twitch-only: the experimental Kick provider (registered
// by default) is not a v1 service, "all" keeps its four services, and Kick
// is never asked.
func TestKickIsNotAV1Service(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	if !e.Config.KickEnabled {
		t.Fatal("Kick should be enabled by default")
	}
	for _, p := range []string{
		"/v1/global/emotes/kick", "/v1/global/emotes/7tv.kick", "/v1/global/emotes/KICK",
		"/v1/channel/adiq/emotes/kick", "/v1/channel/717013/emotes/bttv.kick",
		"/v1/channel/adiq/emotes/kick/proxy?emote=xqcL",
	} {
		if code, body, _ := get(t, e, p); code != 400 || body != `{"error":"Invalid service: kick"}` {
			t.Errorf("%s: %d %s", p, code, body)
		}
	}
	for path, golden := range map[string]string{
		"/v1/global/emotes/all":       "local_global_emotes_all.json",
		"/v1/channel/adiq/emotes/all": "local_channel_adiq_emotes_all.json",
	} {
		want, err := os.ReadFile(filepath.Join(apitest.RepoRoot(t), "testdata", "golden", "v1", golden))
		if err != nil {
			t.Fatal(err)
		}
		if code, body, _ := get(t, e, path); code != 200 || body != string(want) {
			t.Errorf("%s: %d, differs from %s", path, code, golden)
		}
	}
	if n := e.Upstream.Hits(emote.Kick); n != 0 {
		t.Fatalf("v1 asked Kick %d times", n)
	}
}
