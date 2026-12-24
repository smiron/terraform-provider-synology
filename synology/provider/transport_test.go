package provider

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSiteTransport_PinIsForDSMOnly(t *testing.T) {
	var used string
	mark := func(name string) http.RoundTripper {
		return roundTrip(
			func(*http.Request) (*http.Response, error) { used = name; return nil, errors.New("x") },
		)
	}
	tr := &siteTransport{host: "nas.example.com:5001", dsm: mark("dsm"), others: mark("others")}
	request := func(u string, from *http.Request) *http.Request {
		r := httptest.NewRequest(http.MethodGet, u, nil)
		if from != nil {
			r.Response = &http.Response{Request: from}
		}
		return r
	}
	dsm := request("https://NAS.example.com:5001/webapi/entry.cgi", nil)
	site := request("https://packages.example.org/a.spk", nil)
	for name, tt := range map[string]struct {
		req  *http.Request
		want string
	}{
		"DSM":                        {dsm, "dsm"},
		"another site":               {site, "others"},
		"another port":               {request("https://nas.example.com/", nil), "others"},
		"redirect from another site": {request("https://cdn.example.org/a.spk", site), "others"},
		"redirect away from DSM":     {request("https://evil.example.org/", dsm), "dsm"},
		"second redirect away": {
			request("https://b.example.org/", request("https://a.example.org/", dsm)), "dsm",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _ = tr.RoundTrip(tt.req) //nolint:bodyclose // The stand-in answers no response.
			if used != tt.want {
				t.Errorf("used %s, want %s", used, tt.want)
			}
		})
	}
}

func TestNewSiteTransport_KeepsSettingsApart(t *testing.T) {
	pinned := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true,
	} // #nosec G402 -- never connects.
	rt, err := newSiteTransport("https://nas.example.com:5001", &http.Transport{}, pinned)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := rt.(*siteTransport)
	if !ok {
		t.Fatalf("got %T", rt)
	}
	others, ok := st.others.(*http.Transport)
	if !ok || others.TLSClientConfig.InsecureSkipVerify ||
		others.TLSClientConfig.VerifyConnection != nil {
		t.Error("other sites do not get the usual certificate checks")
	}
}

func TestRequestFailed_HidesTheSession(t *testing.T) {
	cause := &url.Error{
		Op:  "Post",
		URL: "https://nas.example.com:5001/webapi/entry.cgi?SynoToken=tok&_sid=sess&api=A",
		Err: errors.New("connection reset"),
	}
	resp, err := requestFailed(nil, cause, 1) //nolint:bodyclose // There is no response.
	if resp != nil || err == nil {
		t.Fatalf("got %v, %v", resp, err)
	}
	if !errors.Is(err, cause) {
		t.Error("the cause is lost")
	}
	for _, s := range []string{"tok", "sess"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("%q shows %q", err, s)
		}
	}
	for _, s := range []string{"https://nas.example.com:5001/webapi/entry.cgi", "connection reset"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("%q lacks %q", err, s)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
