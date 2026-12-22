package writeguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
)

// maxGuardedBody bounds the part of a request the guard reads to find its
// parameters; a bigger request is an upload, whose fields come first.
const maxGuardedBody = 64 << 20

// Transport returns next with the guard in front of it: a refused write
// never leaves the provider.
func (g *Guard) Transport(next http.RoundTripper) http.RoundTripper {
	return &transport{guard: g, next: next}
}

type transport struct {
	guard *Guard
	next  http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	calls, err := readCalls(req)
	if err != nil {
		return nil, fmt.Errorf("write guard: cannot read the request: %w", err)
	}
	for _, c := range calls {
		if err := t.guard.Check(c); err != nil {
			return nil, err
		}
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusOK || len(calls) != 1 {
		return resp, err
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" && !strings.Contains(ct, "json") &&
		!strings.HasPrefix(ct, "text/") {
		return resp, nil
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxGuardedBody))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if readErr != nil {
		return nil, fmt.Errorf("reading DSM's answer: %w", readErr)
	}
	t.guard.Learn(calls[0], body)
	return resp, nil
}

// readCalls reads the API calls in a request, leaving its body to be sent as
// it was. A compound request (SYNO.Entry.Request) holds several.
func readCalls(req *http.Request) ([]Call, error) {
	raw := map[string]string{}
	for k, v := range req.URL.Query() {
		raw[k] = v[len(v)-1]
	}
	if req.Body != nil && req.Body != http.NoBody {
		body, err := io.ReadAll(io.LimitReader(req.Body, maxGuardedBody+1))
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		if len(body) > maxGuardedBody {
			return nil, errors.New("request too large to check")
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		if err := formFields(req.Header.Get("Content-Type"), body, raw); err != nil {
			return nil, err
		}
	}
	api, method := raw["api"], raw["method"]
	for _, k := range []string{"api", "method", "version", "_sid", "SynoToken"} {
		delete(raw, k)
	}
	if api == "SYNO.Entry.Request" {
		return compound(raw)
	}
	if api == "" {
		return nil, nil
	}
	return []Call{{API: api, Method: method, Params: DecodeParams(raw)}}, nil
}

// formFields adds the text fields of a form body to raw.
func formFields(contentType string, body []byte, raw map[string]string) error {
	if contentType == "" {
		return nil
	}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return err
	}
	switch mediaType {
	case "application/x-www-form-urlencoded":
		values, err := url.ParseQuery(string(body))
		if err != nil {
			return err
		}
		for k, v := range values {
			raw[k] = v[len(v)-1]
		}
	case "multipart/form-data":
		r := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := r.NextPart()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if part.FileName() != "" {
				continue
			}
			value, err := io.ReadAll(part)
			if err != nil {
				return err
			}
			raw[part.FormName()] = string(value)
		}
	}
	return nil
}

// compound reads the calls of a SYNO.Entry.Request: each item of its
// "compound" list is a call, with its parameters beside api and method.
func compound(raw map[string]string) ([]Call, error) {
	var items []map[string]any
	if err := json.Unmarshal([]byte(raw["compound"]), &items); err != nil {
		return nil, fmt.Errorf("compound request: %w", err)
	}
	calls := make([]Call, 0, len(items))
	for _, item := range items {
		api, _ := item["api"].(string)
		method, _ := item["method"].(string)
		params := map[string]any{}
		for k, v := range item {
			if k != "api" && k != "method" && k != "version" {
				params[k] = v
			}
		}
		calls = append(calls, Call{API: api, Method: method, Params: params})
	}
	return calls, nil
}
