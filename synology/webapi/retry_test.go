package webapi

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/go-retryablehttp"
)

// retryServer answers every request with fn and counts the requests.
func retryServer(t *testing.T, fn func(w http.ResponseWriter)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var count atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		fn(w)
	}))
	t.Cleanup(s.Close)
	return s, &count
}

// dropConnection closes the connection after DSM has read the request, as a
// DSM that carried out a request but whose reply was lost would appear.
func dropConnection(w http.ResponseWriter) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		panic("the test server cannot drop a connection")
	}
	if conn, _, err := hijacker.Hijack(); err == nil {
		_ = conn.Close()
	}
}

func status(code int) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) { w.WriteHeader(code) }
}

func retryClient() *retryablehttp.Client {
	c := retryablehttp.NewClient()
	c.Logger = nil
	c.RetryMax = 3
	c.RetryWaitMin = time.Millisecond
	c.RetryWaitMax = time.Millisecond
	c.CheckRetry = RetryPolicy
	return c
}

func post(ctx context.Context, t *testing.T, url string) error {
	t.Helper()
	req, err := retryablehttp.NewRequestWithContext(
		ctx, http.MethodPost, url, strings.NewReader("api=SYNO.Core.Share&method=create"),
	)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := retryClient().Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	return err
}

func TestRetryPolicyNeverResendsAWriteWhoseReplyWasLost(t *testing.T) {
	s, count := retryServer(t, dropConnection)

	err := post(context.Background(), t, s.URL)

	if got := count.Load(); got != 1 {
		t.Fatalf("DSM received the write %d times, want once", got)
	}
	var lost *LostReplyError
	if !errors.As(err, &lost) {
		t.Fatalf("error = %v, want a LostReplyError", err)
	}
	if !strings.Contains(err.Error(), "not sent again") {
		t.Errorf("error %q does not say the request was not sent again", err)
	}
}

func TestRetryPolicyResendsARepeatableRequest(t *testing.T) {
	s, count := retryServer(t, dropConnection)

	_ = post(Repeatable(context.Background()), t, s.URL)

	if got := count.Load(); got != 4 {
		t.Fatalf("DSM received the read %d times, want 4 (one and three retries)", got)
	}
}

func TestRetryPolicyServerErrors(t *testing.T) {
	cases := []struct {
		name       string
		code       int
		repeatable bool
		want       int32
	}{
		{"write answered 502", http.StatusBadGateway, false, 1},
		{"read answered 502", http.StatusBadGateway, true, 4},
		{"write answered 503", http.StatusServiceUnavailable, false, 4},
		{"write answered 429", http.StatusTooManyRequests, false, 4},
		{"write answered 501", http.StatusNotImplemented, false, 1},
		{"write answered 200", http.StatusOK, false, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, count := retryServer(t, status(tc.code))
			ctx := context.Background()
			if tc.repeatable {
				ctx = Repeatable(ctx)
			}

			err := post(ctx, t, s.URL)

			if got := count.Load(); got != tc.want {
				t.Errorf("DSM received the request %d times, want %d", got, tc.want)
			}
			if tc.code == http.StatusBadGateway && !tc.repeatable {
				var lost *LostReplyError
				if !errors.As(err, &lost) {
					t.Errorf("error = %v, want a LostReplyError", err)
				}
			}
		})
	}
}

func TestRetryPolicyResendsWhenNoConnectionOpened(t *testing.T) {
	dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}

	retry, err := RetryPolicy(context.Background(), nil, dialErr)

	if !retry || err != nil {
		t.Errorf("RetryPolicy(dial error) = %v, %v; want true, nil", retry, err)
	}
}

func TestRetryPolicyDoesNotResendAfterARead(t *testing.T) {
	readErr := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}

	retry, err := RetryPolicy(context.Background(), nil, readErr)

	if retry {
		t.Error("RetryPolicy resent a write after the connection broke while reading the reply")
	}
	var lost *LostReplyError
	if !errors.As(err, &lost) {
		t.Errorf("error = %v, want a LostReplyError", err)
	}
}

func TestRetryPolicyNeverRetriesACertificateFailure(t *testing.T) {
	certErr := &tls.CertificateVerificationError{Err: errors.New("unknown authority")}

	retry, _ := RetryPolicy(Repeatable(context.Background()), nil, certErr)

	if retry {
		t.Error("RetryPolicy retried a certificate that failed verification")
	}
}

func TestRetryPolicyStopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(Repeatable(context.Background()))
	cancel()

	retry, err := RetryPolicy(ctx, nil, errors.New("connection reset"))

	if retry || !errors.Is(err, context.Canceled) {
		t.Errorf("RetryPolicy(cancelled) = %v, %v; want false, context.Canceled", retry, err)
	}
}
