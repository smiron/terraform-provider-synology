// Package webapitest is a stand-in DSM for tests: an HTTPS server that speaks
// enough of DSM's Web API for the provider to sign in and make calls, and that
// records every call it receives.
package webapitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Call is one request the server received.
type Call struct {
	API     string
	Method  string
	Version int
	// Params are the call's parameters, each decoded from JSON where it
	// parses as JSON and kept as the raw string otherwise. Numbers are
	// json.Number.
	Params map[string]any
	// Raw are the parameters exactly as sent.
	Raw map[string]string
	// Files are the files uploaded with the call, and FileNames their names,
	// by form field.
	Files     map[string][]byte
	FileNames map[string]string
}

// Handler answers one API method: the "data" of the answer, or a non-zero DSM
// error code.
type Handler func(c Call) (data any, code int)

// File, returned by a Handler as its data, is sent as the raw body of the
// reply, as DSM sends a file to download.
type File []byte

// maxRequestBytes bounds the size of a request the server reads.
const maxRequestBytes = 64 << 20

// LostReply, returned by a Handler as its code, closes the connection instead
// of answering: the call was carried out, but its reply never arrives.
const LostReply = -1

// Server is a stand-in DSM.
type Server struct {
	*httptest.Server

	mu       sync.Mutex
	handlers map[string]Handler
	versions map[string]int
	// plain names the APIs listed as not taking JSON parameters.
	plain  map[string]bool
	calls  []Call
	logins []Call
	// model and serial are what SYNO.Core.System info reports, unless a
	// handler for it is registered.
	model, serial string
}

// New starts a server that is closed when the test ends. It also clears the
// environment variables the provider would otherwise read, so that a
// developer's own SYNOLOGY_* settings can neither slow a test down (a TOTP
// secret makes sign-in wait for the next 30-second window) nor point it at a
// real NAS.
func New(t testing.TB) *Server {
	t.Helper()
	for _, name := range []string{
		"SYNOLOGY_HOST", "SYNOLOGY_USER", "SYNOLOGY_PASSWORD", "SYNOLOGY_PASSWORD_FILE", "SYNOLOGY_OTP_SECRET",
		"SYNOLOGY_SKIP_CERT_CHECK", "SYNOLOGY_CA_FILE", "SYNOLOGY_TLS_SPKI_SHA256",
		"SYNOLOGY_SESSION_CACHE", "SYNOLOGY_SESSION_CACHE_PATH",
		"SYNOLOGY_ALLOW_SCRIPT_TASKS", "SYNOLOGY_ALLOW_ROOT_TASKS", "SYNOLOGY_ALLOW_NAS_REBIND",
		"SYNOLOGY_ACC_EXTERNAL", "SYNOLOGY_ACC_WRITE_PREFIX", "SYNOLOGY_ACC_WRITE_SETTINGS", "SYNOLOGY_ACC_WRITE_ALLOW",
	} {
		t.Setenv(name, "")
	}

	s := &Server{
		handlers: map[string]Handler{"SYNO.Core.System info": nil},
		versions: map[string]int{"SYNO.Core.System": 1},
		plain:    map[string]bool{},
		model:    "DS-TEST",
		serial:   "TEST0000001",
	}
	s.handlers["SYNO.Core.System info"] = func(Call) (any, int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return map[string]any{"model": s.model, "serial": s.serial}, 0
	}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// ProviderConfig is a provider block that points the provider at the server.
// It turns certificate checks off: the server's certificate is self-signed.
func (s *Server) ProviderConfig() string {
	return s.ProviderBlock("skip_cert_check = true")
}

// ProviderBlock is a provider block that points the provider at the server,
// with the given arguments added.
func (s *Server) ProviderBlock(arguments string) string {
	return fmt.Sprintf(`
provider "synology" {
  host     = %q
  user     = "terraform"
  password = "not-a-real-password"
  %s
}
`, s.URL, arguments)
}

func key(api, method string) string { return api + " " + method }

// Handle registers the answer to one API method. The API is listed at
// version 1 unless SetVersion says otherwise.
func (s *Server) Handle(api, method string, h Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[key(api, method)] = h
	if _, ok := s.versions[api]; !ok {
		s.versions[api] = 1
	}
}

// SetPlainFormat lists an API as one that takes its parameters as plain
// strings, as DSM's older APIs do. Every other API is listed as taking JSON,
// and the server then refuses a parameter that is not JSON with code 120:
// stricter than DSM, which would guess, so that a string sent without its
// quotes fails a test instead of passing by luck.
func (s *Server) SetPlainFormat(api string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plain[api] = true
}

// SetIdentity changes the model and serial number the server reports, as
// another NAS behind the same address would.
func (s *Server) SetIdentity(model, serial string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.model, s.serial = model, serial
}

// SetVersion sets the newest version the server lists for an API.
func (s *Server) SetVersion(api string, version int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.versions[api] = version
}

// Remove makes the server stop listing an API, as a DSM does once the package
// that provides it is uninstalled.
func (s *Server) Remove(api string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.versions, api)
	for k := range s.handlers {
		if strings.HasPrefix(k, api+" ") {
			delete(s.handlers, k)
		}
	}
}

// Calls returns the calls received for one API method, oldest first.
func (s *Server) Calls(api, method string) []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Call
	for _, c := range s.calls {
		if c.API == api && c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

// Logins returns the sign-ins received, oldest first. Their parameters are
// as sent: "account" and "passwd" among them.
func (s *Server) Logins() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.logins...)
}

// Reset forgets the calls received so far.
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
}

// Store is the state behind a settings API: its read method answers with it,
// its write method merges the call's parameters into it.
type Store struct {
	mu       sync.Mutex
	values   map[string]any
	readOnly map[string]bool
}

// Get returns a copy of the stored values.
func (st *Store) Get() map[string]any {
	st.mu.Lock()
	defer st.mu.Unlock()
	return maps.Clone(st.values)
}

// Set changes one stored value, as someone changing it in DSM would.
func (st *Store) Set(name string, value any) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.values[name] = Normalize(value)
}

// ReadOnly makes the write method ignore the named keys, as DSM does for the
// status values it returns next to the settings.
func (st *Store) ReadOnly(names ...string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, name := range names {
		st.readOnly[name] = true
	}
}

// Settings registers a settings API with the given read and write methods
// ("get" and "set" for most of DSM) holding the given values.
func (s *Server) Settings(api, readMethod, writeMethod string, values map[string]any) *Store {
	st := &Store{values: map[string]any{}, readOnly: map[string]bool{}}
	for name, value := range values {
		st.values[name] = Normalize(value)
	}
	s.Handle(api, readMethod, func(Call) (any, int) {
		return st.Get(), 0
	})
	s.Handle(api, writeMethod, func(c Call) (any, int) {
		st.mu.Lock()
		defer st.mu.Unlock()
		for name, value := range c.Params {
			if !st.readOnly[name] {
				st.values[name] = value
			}
		}
		return nil, 0
	})
	return st
}

// Normalize round-trips a value through JSON, so that it compares equal to
// the same value decoded from a call's parameters: numbers become
// json.Number, typed slices and maps become []any and map[string]any.
func Normalize(value any) any {
	b, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("webapitest: value is not JSON: %v", err))
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		panic(fmt.Sprintf("webapitest: %v", err))
	}
	return out
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/webapi/entry.cgi") {
		http.NotFound(w, r)
		return
	}
	// No test sends more than this; a bigger request is refused rather than
	// read into memory.
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)

	// An upload sends every parameter, and the file, as multipart form
	// data; any other call as a URL query or form.
	files := map[string][]byte{}
	fileNames := map[string]string{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		// #nosec G120 -- the body is limited by http.MaxBytesReader above.
		if err := r.ParseMultipartForm(maxRequestBytes); err != nil {
			writeError(w, 101)
			return
		}
		for field, headers := range r.MultipartForm.File {
			for _, h := range headers {
				f, err := h.Open()
				if err != nil {
					writeError(w, 101)
					return
				}
				b, err := io.ReadAll(f)
				_ = f.Close()
				if err != nil {
					writeError(w, 101)
					return
				}
				files[field] = b
				fileNames[field] = h.Filename
			}
		}
	} else if err := r.ParseForm(); err != nil {
		writeError(w, 101)
		return
	}

	c := Call{
		API:       r.Form.Get("api"),
		Method:    r.Form.Get("method"),
		Params:    map[string]any{},
		Raw:       map[string]string{},
		Files:     files,
		FileNames: fileNames,
	}
	c.Version, _ = strconv.Atoi(r.Form.Get("version"))
	s.mu.Lock()
	plain := s.plain[c.API]
	s.mu.Unlock()
	builtIn := c.API == "SYNO.API.Auth" || c.API == "SYNO.API.Info"
	notJSON := ""
	for name, values := range r.Form {
		switch name {
		case "api", "method", "version", "_sid", "SynoToken":
			continue
		}
		raw := values[len(values)-1]
		c.Raw[name] = raw
		if plain || builtIn {
			c.Params[name] = raw
			continue
		}
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err == nil && !dec.More() {
			c.Params[name] = v
		} else {
			c.Params[name] = raw
			notJSON = name
		}
	}

	switch key(c.API, c.Method) {
	case "SYNO.API.Auth login":
		s.mu.Lock()
		s.logins = append(s.logins, c)
		s.mu.Unlock()
		writeData(w, map[string]any{
			"sid": "test-sid", "synotoken": "test-token", "did": "test-did",
		})
		return
	case "SYNO.API.Info query":
		writeData(w, s.apiList())
		return
	}

	s.mu.Lock()
	s.calls = append(s.calls, c)
	h, found := s.handlers[key(c.API, c.Method)]
	_, apiKnown := s.versions[c.API]
	s.mu.Unlock()

	if notJSON != "" {
		writeError(w, 120)
		return
	}
	if !found {
		if apiKnown {
			writeError(w, 103)
		} else {
			writeError(w, 102)
		}
		return
	}
	data, code := h(c)
	if code == LostReply {
		if hijacker, ok := w.(http.Hijacker); ok {
			if conn, _, err := hijacker.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
		return
	}
	if code != 0 {
		writeError(w, code)
		return
	}
	if f, ok := data.(File); ok {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(f)
		return
	}
	writeData(w, data)
}

func (s *Server) apiList() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{}
	for name, version := range s.versions {
		entry := map[string]any{
			"path":       "entry.cgi",
			"minVersion": 1,
			"maxVersion": version,
		}
		if !s.plain[name] {
			entry["requestFormat"] = "JSON"
		}
		out[name] = entry
	}
	return out
}

func writeData(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	body := map[string]any{"success": true}
	if data != nil {
		body["data"] = data
	}
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, code int) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": false,
		"error":   map[string]any{"code": code},
	})
}
