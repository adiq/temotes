package httpx

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestClientIPTrustMatrix(t *testing.T) {
	trusted := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("2001:db8:cf::/48"),
	}
	tests := []struct {
		name    string
		header  string
		remote  string
		values  []string
		want    string
		wantKey string
	}{
		{name: "untrusted peer cannot spoof", header: "CF-Connecting-IP", remote: "203.0.113.9:4000",
			values: []string{"1.1.1.1"}, want: "203.0.113.9", wantKey: "203.0.113.9"},
		{name: "trusted peer honoured", header: "CF-Connecting-IP", remote: "10.1.2.3:4000",
			values: []string{"198.51.100.7"}, want: "198.51.100.7"},
		{name: "trusted v6 peer honoured", header: "CF-Connecting-IP", remote: "[2001:db8:cf::1]:443",
			values: []string{"198.51.100.7"}, want: "198.51.100.7"},
		{name: "trusted peer, header missing", header: "CF-Connecting-IP", remote: "10.1.2.3:4000",
			want: "10.1.2.3"},
		{name: "trusted peer, garbage header", header: "CF-Connecting-IP", remote: "10.1.2.3:4000",
			values: []string{"not-an-ip"}, want: "10.1.2.3"},
		{name: "header disabled", header: "", remote: "10.1.2.3:4000",
			values: []string{"198.51.100.7"}, want: "10.1.2.3"},
		{name: "xff rightmost untrusted wins", header: "X-Forwarded-For", remote: "10.0.0.1:1",
			values: []string{"6.6.6.6, 198.51.100.7, 10.0.0.2"}, want: "198.51.100.7"},
		{name: "xff multiple lines", header: "X-Forwarded-For", remote: "10.0.0.1:1",
			values: []string{"6.6.6.6", "198.51.100.8"}, want: "198.51.100.8"},
		{name: "xff all trusted -> leftmost", header: "X-Forwarded-For", remote: "10.0.0.1:1",
			values: []string{"10.9.9.9, 10.0.0.2"}, want: "10.9.9.9"},
		{name: "header with port and mapped v4", header: "X-Real-IP", remote: "10.0.0.1:1",
			values: []string{"[::ffff:198.51.100.9]:5555"}, want: "198.51.100.9"},
		{name: "ipv6 client keyed by /64", header: "CF-Connecting-IP", remote: "10.0.0.1:1",
			values: []string{"2001:db8:1:2:3:4:5:6"}, want: "2001:db8:1:2:3:4:5:6", wantKey: "2001:db8:1:2::/64"},
		{name: "ipv6 peer with zone", header: "", remote: "[fe80::1%eth0]:80",
			want: "fe80::1", wantKey: "fe80::/64"},
		{name: "unparseable remote", header: "", remote: "@", want: "invalid IP", wantKey: "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got netip.Addr
			var gotKey string
			h := ClientIP(ClientIPConfig{TrustedProxies: trusted, Header: tt.header})(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got = ClientAddr(r)
					gotKey = ClientKey(r)
					if _, ok := ClientIPFromContext(r.Context()); !ok {
						t.Error("not stored in context")
					}
				}))
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tt.remote
			for _, v := range tt.values {
				r.Header.Add(tt.header, v)
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
			if got.String() != tt.want {
				t.Errorf("addr = %v, want %v", got, tt.want)
			}
			if tt.wantKey != "" && gotKey != tt.wantKey {
				t.Errorf("key = %q, want %q", gotKey, tt.wantKey)
			}
		})
	}
}

func TestClientAddrWithoutMiddleware(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "192.0.2.5:1234"
	r.Header.Set("CF-Connecting-IP", "1.1.1.1")
	if got := ClientAddr(r).String(); got != "192.0.2.5" {
		t.Fatalf("got %s", got)
	}
}
