// Package webapi calls DSM Web APIs that have no dedicated function in the
// go-synology client, and converts their JSON to and from Terraform values.
//
// DSM offers several hundred APIs and the client covers a small part of them.
// Call reaches any of them by name, which is what lets the provider manage
// settings it has no typed resource for.
package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/synology-community/go-synology/pkg/api"
	"github.com/synology-community/terraform-provider-synology/synology/writeguard"
)

// Params are the parameters of one call, by name. Values are plain Go values
// (string, bool, numbers, slices, maps); Call encodes them for DSM.
type Params map[string]any

// encodedParams are parameters in the form DSM receives them. The type
// implements the client's query.Encoder so that arbitrary names can be sent
// through api.Post, which otherwise takes a struct with one field per name.
type encodedParams map[string]string

// EncodeValues implements query.Encoder.
func (p encodedParams) EncodeValues(_ string, v *url.Values) error {
	for name, value := range p {
		v.Set(name, value)
	}
	return nil
}

type request struct {
	Params encodedParams `url:"params"`
}

// encode renders the parameters the way DSM's own UI sends them. An API whose
// request format is JSON parses every parameter as a JSON value, so a string
// must arrive quoted: unquoted, "true" or "123" would be read as a bool or a
// number. Older APIs take strings as they are.
func (p Params) encode(jsonFormat bool) (encodedParams, error) {
	out := make(encodedParams, len(p))
	for name, value := range p {
		if s, ok := value.(string); ok && !jsonFormat {
			out[name] = s
			continue
		}
		b, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("parameter %q: %w", name, err)
		}
		out[name] = string(b)
	}
	return out, nil
}

// Error is a failed DSM call. DSM reports failures as a number whose meaning
// depends on the API, so the API and method are kept with it.
type Error struct {
	API    string
	Method string
	Code   int
	Err    error
}

func (e *Error) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf(
			"%s %s: DSM error %d: %s", e.API, e.Method, e.Code, describe(e.Code, e.Err),
		)
	}
	return fmt.Sprintf("%s %s: %v", e.API, e.Method, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// commonErrors are the codes that mean the same for every API. Codes from 400
// up belong to one API each, and the client's global table would mislabel
// them: SYNO.Core.Share answers 402 for a share that does not exist, which
// that table calls "System is too busy".
var commonErrors = api.ErrorSummary{
	100: "unknown error",
	101: "a parameter of the API, method or version is missing",
	102: "the API does not exist on this DSM (is its package installed?)",
	103: "the API has no such method",
	104: "the API does not support this version",
	105: "the signed-in account does not have permission",
	106: "the session timed out",
	107: "the session was interrupted by a duplicate login",
	114: "a required parameter is missing",
	117: "DSM reported a system error",
	119: "the session ID is not valid",
	120: "a parameter has a value DSM does not accept",
}

func commonErrorSummaries() api.ErrorSummary { return commonErrors }

// apiError returns the client's error value behind err, if it is one.
func apiError(err error) (api.ApiError, bool) {
	switch e := err.(type) {
	case api.ApiError:
		return e, true
	case api.NotFoundError:
		return api.ApiError(e), true
	case api.PermissionDeniedError:
		return api.ApiError(e), true
	}
	return api.ApiError{}, false
}

// describe gives the text for a code, with whatever detail DSM attached.
func describe(code int, err error) string {
	text, known := commonErrors[code]
	if !known {
		text = "see the API's own error codes"
	}
	apiErr, _ := apiError(err)
	details := make([]string, 0, len(apiErr.Errors))
	for _, fields := range apiErr.Errors {
		if len(fields.Fields) == 0 {
			continue
		}
		if b, mErr := json.Marshal(fields.Fields); mErr == nil {
			details = append(details, string(b))
		}
	}
	if len(details) > 0 {
		sort.Strings(details)
		text += " " + strings.Join(details, " ")
	}
	return text
}

// ErrorCode returns the DSM error code carried by err, if it has one.
func ErrorCode(err error) (int, bool) {
	var e *Error
	if errors.As(err, &e) && e.Code != 0 {
		return e.Code, true
	}
	return 0, false
}

// IsCode reports whether err is a DSM error with one of the given codes.
func IsCode(err error, codes ...int) bool {
	code, ok := ErrorCode(err)
	if !ok {
		return false
	}
	for _, c := range codes {
		if c == code {
			return true
		}
	}
	return false
}

func wrap(apiName, method string, err error) error {
	e := &Error{API: apiName, Method: method, Err: err}
	if apiErr, ok := apiError(err); ok {
		e.Code = apiErr.Code
	}
	return e
}

// Info describes one API as DSM reports it.
type Info struct {
	MinVersion int
	MaxVersion int
	// JSONFormat is whether the API parses each parameter as a JSON value.
	JSONFormat bool
}

// infoCache holds each client's API list. The list is about 90 KB and rarely
// changes within a Terraform run, so it is read once and read again only when
// an API is not in it.
var infoCache sync.Map // api.Api -> *clientInfo

type clientInfo struct {
	mu   sync.Mutex
	apis map[string]Info
}

// Lookup returns what the DSM behind client reports about apiName.
func Lookup(ctx context.Context, client api.Api, apiName string) (Info, error) {
	entry, _ := infoCache.LoadOrStore(client, &clientInfo{})
	ci, ok := entry.(*clientInfo)
	if !ok {
		return Info{}, fmt.Errorf("internal error: unexpected API info cache entry %T", entry)
	}
	ci.mu.Lock()
	defer ci.mu.Unlock()

	if ci.apis != nil {
		if info, found := ci.apis[apiName]; found {
			return info, nil
		}
	}
	// Not listed, or nothing read yet. An API can appear during a run: a
	// package installed by an earlier resource brings its own. So a miss
	// is checked against a fresh list before it is reported.
	apis, err := loadInfo(ctx, client)
	if err != nil {
		return Info{}, err
	}
	ci.apis = apis
	info, found := ci.apis[apiName]
	if !found {
		return Info{}, &Error{
			API:    apiName,
			Method: "(lookup)",
			Code:   102,
			Err:    errors.New("not in the DSM's API list"),
		}
	}
	return info, nil
}

func loadInfo(ctx context.Context, client api.Api) (map[string]Info, error) {
	method := api.Method{
		API:            api.API_Info,
		Version:        1,
		Method:         "query",
		ErrorSummaries: commonErrorSummaries,
	}
	// SYNO.API.Info is not a JSON-format API: "all" goes unquoted.
	res, err := api.Post[map[string]api.InfoData](
		client, ctx, &request{Params: encodedParams{"query": "all"}}, method,
	)
	if err != nil {
		return nil, wrap(api.API_Info, "query", err)
	}
	out := make(map[string]Info, len(*res))
	for name, d := range *res {
		out[name] = Info{
			MinVersion: d.MinVersion,
			MaxVersion: d.MaxVersion,
			JSONFormat: strings.EqualFold(d.RequestFormat, "JSON"),
		}
	}
	return out, nil
}

// Call invokes method of apiName and returns the "data" of DSM's answer,
// undecoded. A version of 0 means the newest version the DSM offers.
func Call(
	ctx context.Context,
	client api.Api,
	apiName, method string,
	version int,
	params Params,
) (json.RawMessage, error) {
	info, err := Lookup(ctx, client, apiName)
	if err != nil {
		return nil, err
	}
	if version == 0 {
		version = info.MaxVersion
	}

	encoded, err := params.encode(info.JSONFormat)
	if err != nil {
		return nil, &Error{API: apiName, Method: method, Err: err}
	}

	res, err := api.Post[json.RawMessage](client, ctx, &request{Params: encoded}, api.Method{
		API:            apiName,
		Version:        version,
		Method:         method,
		ErrorSummaries: commonErrorSummaries,
	})
	if err != nil {
		return nil, wrap(apiName, method, err)
	}
	if res == nil || len(*res) == 0 {
		return json.RawMessage("null"), nil
	}
	return *res, nil
}

// CallInto is Call with the answer decoded into out.
func CallInto(
	ctx context.Context,
	client api.Api,
	apiName, method string,
	version int,
	params Params,
	out any,
) error {
	raw, err := Call(ctx, client, apiName, method, version, params)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &Error{
			API:    apiName,
			Method: method,
			Err:    fmt.Errorf("unexpected answer from DSM: %w", err),
		}
	}
	return nil
}

// writeLock serializes calls that change DSM. Terraform applies resources in
// parallel, and several settings pages restart the service they configure
// (a change to DSM's ports reloads its web server); two such writes at once
// can cut each other off.
var writeLock sync.Mutex

// Write runs fn while no other write to DSM is in progress.
func Write(fn func() error) error {
	writeLock.Lock()
	defer writeLock.Unlock()
	return fn()
}

// IsRead reports whether a method only reads, by its name, as the
// acceptance tests' write guard judges it.
func IsRead(method string) bool { return writeguard.IsRead(method) }
