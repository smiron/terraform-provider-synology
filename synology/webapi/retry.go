package webapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/synology-community/terraform-provider-synology/synology/writeguard"
)

// repeatableKey marks a context whose requests are safe to send twice.
type repeatableKey struct{}

// Repeatable returns a context whose requests the client may send again when
// a reply is lost. Every request made with it must be safe to carry out
// twice: a read, which leaves DSM as it was, or a sign-in.
func Repeatable(ctx context.Context) context.Context {
	return context.WithValue(ctx, repeatableKey{}, true)
}

// IsRepeatable reports whether ctx was marked by Repeatable.
func IsRepeatable(ctx context.Context) bool {
	v, _ := ctx.Value(repeatableKey{}).(bool)
	return v
}

// RetryPolicy decides whether the client sends a failed request again. It
// takes the place of the HTTP client's default policy, which sends any
// request again after a lost connection or a 5xx answer.
//
// A request whose reply is lost may still have been carried out: DSM may
// have created the shared folder, run the task or restarted the service
// before the connection dropped. Sending it again could do the same thing a
// second time, or fail in a way that hides that the first attempt worked. So
// a request is sent again only when DSM certainly did not receive it (no
// connection could be opened, or DSM answered that it is too busy), or when
// its context is marked Repeatable. A certificate that fails verification is
// never retried: the next attempt would fail the same way.
func RetryPolicy(ctx context.Context, resp *http.Response, err error) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		var refusal *writeguard.Refusal
		switch {
		case errors.As(err, &refusal):
			// The acceptance tests' write guard kept the request back:
			// DSM never saw it, and it would be refused again.
			return false, refusal
		case isCertificateError(err):
			return false, err
		case neverSent(err):
			return true, nil
		case IsRepeatable(ctx):
			return true, nil
		}
		return false, &LostReplyError{Err: err}
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode == http.StatusServiceUnavailable:
		// DSM declined the request without carrying it out.
		return true, nil
	case resp.StatusCode == 0 ||
		(resp.StatusCode >= 500 && resp.StatusCode != http.StatusNotImplemented):
		status := fmt.Errorf("DSM answered with HTTP status %s", resp.Status)
		if IsRepeatable(ctx) {
			return true, status
		}
		return false, &LostReplyError{Err: status}
	}
	return false, nil
}

// LostReplyError is a request that may have changed DSM but whose reply did
// not arrive. It was not sent again.
type LostReplyError struct {
	Err error
}

func (e *LostReplyError) Error() string {
	return fmt.Sprintf(
		"%v. DSM may have carried out the request, so it was not sent again: "+
			"run terraform plan to see what DSM has now", e.Err,
	)
}

func (e *LostReplyError) Unwrap() error { return e.Err }

// neverSent reports whether err happened before any of the request could
// reach DSM.
func neverSent(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) && (opErr.Op == "dial" || opErr.Op == "proxyconnect") {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	// net/http reports a handshake that timed out with an unexported type.
	// The request is sent only after the handshake completes.
	return strings.Contains(err.Error(), "TLS handshake timeout")
}

// isCertificateError reports whether err is DSM's certificate failing
// verification.
func isCertificateError(err error) bool {
	var verifyErr *tls.CertificateVerificationError
	var authorityErr x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var invalidErr x509.CertificateInvalidError
	return errors.As(err, &verifyErr) ||
		errors.As(err, &authorityErr) ||
		errors.As(err, &hostnameErr) ||
		errors.As(err, &invalidErr)
}
