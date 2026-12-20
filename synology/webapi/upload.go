package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"sort"
	"strconv"

	"github.com/hashicorp/go-retryablehttp"
	"github.com/synology-community/go-synology/pkg/api"
)

// UploadFile is one file of an upload.
type UploadFile struct {
	// Field is the form field DSM reads the file from, and Name its file
	// name.
	Field, Name string
	Content     []byte
}

// Upload calls a method that takes multipart form data, such as importing a
// certificate. DSM reads multipart values as they are, so text fields are
// not JSON-encoded. The fields go first, sorted by name, then the files in
// the order given. Such a method also wants the session in a cookie, not
// only in the URL: without it DSM answers 119.
//
// An upload changes DSM, so the retry policy never sends it again once DSM
// may have received it.
func Upload(
	ctx context.Context,
	client api.Api,
	apiName, method string,
	version int,
	fields map[string]string,
	files []UploadFile,
) (json.RawMessage, error) {
	if version == 0 {
		info, err := Lookup(ctx, client, apiName)
		if err != nil {
			return nil, err
		}
		version = info.MaxVersion
	}
	creds := client.Credentials()

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	head := [][2]string{
		{
			"api",
			apiName,
		},
		{"version", strconv.Itoa(version)},
		{"method", method},
		{"_sid", creds.SessionID},
	}
	for _, f := range head {
		if err := w.WriteField(f[0], f[1]); err != nil {
			return nil, &Error{API: apiName, Method: method, Err: err}
		}
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := w.WriteField(name, fields[name]); err != nil {
			return nil, &Error{API: apiName, Method: method, Err: err}
		}
	}
	for _, f := range files {
		part, err := w.CreateFormFile(f.Field, f.Name)
		if err == nil {
			_, err = part.Write(f.Content)
		}
		if err != nil {
			return nil, &Error{API: apiName, Method: method, Err: err}
		}
	}
	if err := w.Close(); err != nil {
		return nil, &Error{API: apiName, Method: method, Err: err}
	}

	req, err := retryablehttp.NewRequestWithContext(
		ctx, http.MethodPost, client.BaseUrl().String(), body.Bytes(),
	)
	if err != nil {
		return nil, &Error{API: apiName, Method: method, Err: err}
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	if creds.Token != "" {
		req.Header.Set("X-SYNO-TOKEN", creds.Token)
	}
	req.Header.Set("Cookie", creds.GetCookie())

	resp, err := client.Client().Do(req)
	if err != nil {
		return nil, &Error{API: apiName, Method: method, Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &Error{API: apiName, Method: method, Err: err}
	}
	var answer struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, &Error{
			API: apiName, Method: method,
			Err: fmt.Errorf("unexpected answer from DSM (HTTP %s): %w", resp.Status, err),
		}
	}
	if !answer.Success {
		return nil, &Error{
			API: apiName, Method: method, Code: answer.Error.Code,
			Err: api.ApiError{Code: answer.Error.Code},
		}
	}
	if len(answer.Data) == 0 {
		return json.RawMessage("null"), nil
	}
	return answer.Data, nil
}
