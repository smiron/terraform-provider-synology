package provider

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// siteTransport sends requests for DSM with the provider's TLS settings, and
// requests for other sites, such as one a package is downloaded from, with
// the system's usual checks: a pin of DSM's certificate says nothing about
// another site's.
type siteTransport struct {
	host        string
	dsm, others http.RoundTripper
}

// newSiteTransport returns a transport for the DSM at host, a URL. dsm is
// changed to use cfg.
func newSiteTransport(
	host string,
	dsm *http.Transport,
	cfg *tls.Config,
) (http.RoundTripper, error) {
	u, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("host: %w", err)
	}
	others := dsm.Clone()
	others.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	dsm.TLSClientConfig = cfg
	return &siteTransport{host: u.Host, dsm: dsm, others: others}, nil
}

// RoundTrip implements http.RoundTripper.
func (t *siteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// A redirect away from DSM may carry the session or the password, so it
	// is held to DSM's certificate too.
	for r := req; r != nil; {
		if strings.EqualFold(r.URL.Host, t.host) {
			return t.dsm.RoundTrip(req)
		}
		if r.Response == nil {
			break
		}
		r = r.Response.Request
	}
	return t.others.RoundTrip(req)
}

// CloseIdleConnections closes both transports' idle connections.
func (t *siteTransport) CloseIdleConnections() {
	for _, rt := range []http.RoundTripper{t.dsm, t.others} {
		if c, ok := rt.(interface{ CloseIdleConnections() }); ok {
			c.CloseIdleConnections()
		}
	}
}

// urlQuery is the query of a URL in a message.
var urlQuery = regexp.MustCompile(`(https?://[^\s"?]+)\?[^\s"]*[^\s":]`)

// requestError is a failed request without the query of its URL, which holds
// the session's id and token.
type requestError struct {
	msg string
	err error
}

func (e *requestError) Error() string { return e.msg }
func (e *requestError) Unwrap() error { return e.err }

// requestFailed is the client's ErrorHandler: it takes the place of the
// default message, which shows the whole URL.
func requestFailed(resp *http.Response, err error, tries int) (*http.Response, error) {
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		status := "no answer"
		if resp != nil {
			status = "HTTP status " + resp.Status
		}
		return nil, fmt.Errorf("request to DSM failed after %d attempt(s): %s", tries, status)
	}
	return nil, &requestError{
		msg: fmt.Sprintf("request failed after %d attempt(s): %s", tries,
			urlQuery.ReplaceAllString(err.Error(), "$1")),
		err: err,
	}
}
