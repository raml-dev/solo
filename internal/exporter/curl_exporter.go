// Copyright 2026-present raml-dev
// SPDX-License-Identifier: AGPL-3.0-only

package exporter

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"solo/internal/auth"
	"solo/internal/collection"
	"sort"
	"strconv"
	"strings"
)

// CurlExportRequest holds the already-resolved request data to be rendered as a cURL command.
type CurlExportRequest struct {
	Method   string                        `json:"method"`
	URL      string                        `json:"url"`
	Headers  map[string]string             `json:"headers"`
	Body     string                        `json:"body"`
	Auth     *collection.AuthConfiguration `json:"auth,omitempty"`
	Download bool                          `json:"download,omitempty"`
}

var (
	curlPlaceholderCharacters = regexp.MustCompile(`[^A-Z0-9_]`)
	curlScriptTokenPath       = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
)

type curlRenderOptions struct {
	form           url.Values
	captureToken   bool
	useAccessToken bool
}

// GenerateCurl renders a resolved HTTP request and its OAuth token request, when needed.
func GenerateCurl(req CurlExportRequest) string {
	req, useOAuth := prepareCurlAuthorization(req)
	requestCurl := renderCurl(req, curlRenderOptions{})
	if !useOAuth {
		return requestCurl
	}

	tokenRequest, form := prepareCurlTokenRequest(*req.Auth)
	tokenPath := strconv.Quote(auth.TokenResponsePath(*req.Auth))
	return strings.Join([]string{
		"# 1. Fill in the placeholders and obtain the access token.",
		renderCurl(tokenRequest, curlRenderOptions{form: form}),
		"",
		"# 2. Replace <ACCESS_TOKEN> with the value at " + tokenPath + " in the token response.",
		requestCurl,
	}, "\n")
}

// GenerateCurlScript renders an OAuth export that fetches its own access token.
func GenerateCurlScript(req CurlExportRequest) (string, error) {
	req, useOAuth := prepareCurlAuthorization(req)
	if !useOAuth {
		return renderCurl(req, curlRenderOptions{}), nil
	}

	tokenPath := auth.TokenResponsePath(*req.Auth)
	if !curlScriptTokenPath.MatchString(tokenPath) {
		return "", fmt.Errorf("cannot download an automatic OAuth script for token path %q; use a dotted path such as access_token or data.0.token, or copy the preview", tokenPath)
	}
	tokenRequest, form := prepareCurlTokenRequest(*req.Auth)
	tokenCurl := renderCurl(tokenRequest, curlRenderOptions{form: form, captureToken: true})
	requestCurl := renderCurl(req, curlRenderOptions{useAccessToken: true})

	return fmt.Sprintf(`#!/bin/sh
# Fill in any placeholders before running this script.

if ! command -v jq >/dev/null 2>&1; then
  printf '%%s\n' 'OAuth token extraction requires jq.' >&2
  exit 1
fi

if ! token_response=$(
%s
); then
  printf '%%s\n' 'The OAuth token request failed.' >&2
  exit 1
fi

if ! access_token=$(printf '%%s' "$token_response" | jq -ers --arg path '%s' '
  select(length == 1) | .[0] |
  reduce ($path | split(".")[]) as $key (.;
    if type == "object" then .[$key]
    elif type == "array" and ($key | test("^(0|[1-9][0-9]*)$")) then .[$key | tonumber]
    else null end
  ) | select(type == "string" and length > 0 and (test("[[:space:][:cntrl:]]") | not))
'); then
  printf '%%s\n' 'The OAuth response did not contain a usable access token.' >&2
  exit 1
fi
unset token_response

%s
`, tokenCurl, tokenPath, requestCurl), nil
}

func prepareCurlAuthorization(req CurlExportRequest) (CurlExportRequest, bool) {
	req.Headers = maps.Clone(req.Headers)
	var authorization string
	for key, value := range req.Headers {
		if !strings.EqualFold(key, "Authorization") {
			continue
		}
		fields := strings.Fields(value)
		if len(fields) == 0 {
			continue
		}
		authorization = value
		switch strings.ToLower(fields[0]) {
		case "basic":
			req.Headers[key] = "Basic <BASE64_CREDENTIALS>"
		case "bearer":
			req.Headers[key] = "Bearer <ACCESS_TOKEN>"
		}
	}

	mode := auth.RequestMode(req.Auth, authorization)
	if mode == collection.AuthModeBearer || mode == collection.AuthModeOAuth2 {
		maps.DeleteFunc(req.Headers, func(key, _ string) bool {
			return strings.EqualFold(key, "Authorization")
		})
		if req.Headers == nil {
			req.Headers = make(map[string]string)
		}
		req.Headers["Authorization"] = "Bearer <ACCESS_TOKEN>"
	}

	return req, mode == collection.AuthModeOAuth2
}

func prepareCurlTokenRequest(config collection.AuthConfiguration) (CurlExportRequest, url.Values) {
	tokenURL := config.TokenURL
	if strings.TrimSpace(tokenURL) == "" {
		tokenURL = "<TOKEN_URL>"
	}
	form := auth.TokenRequestForm(config.Template)
	for key, values := range form {
		// The template allows arbitrary parameters. Only export known public literal values.
		switch key {
		case "grant_type", "client_id", "scope":
			if !strings.Contains(values[0], "{{") {
				continue
			}
		}
		placeholder := curlPlaceholderCharacters.ReplaceAllString(strings.ToUpper(key), "_")
		if placeholder == "" {
			placeholder = "VALUE"
		}
		form.Set(key, "<"+placeholder+">")
	}
	return CurlExportRequest{
		Method:  auth.TokenRequestMethod,
		URL:     tokenURL,
		Headers: map[string]string{"Content-Type": auth.TokenRequestContentType},
	}, form
}

// Header keys are sorted alphabetically for deterministic output.
// Single quotes inside URL, header values, and body are escaped with the '\” technique.
func renderCurl(req CurlExportRequest, opts curlRenderOptions) string {
	command := "curl"
	if opts.captureToken {
		command += " --disable --fail --silent --show-error"
	}
	lines := []string{command + " \\"}
	lines = append(lines, "  -X "+req.Method+" \\")
	lines = append(lines, "  '"+escapeSingleQuote(req.URL)+"'")

	// Sort header keys for deterministic output
	keys := make([]string, 0, len(req.Headers))
	for k := range req.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		if opts.useAccessToken && k == "Authorization" {
			lines = append(lines, `  -H "Authorization: Bearer $access_token"`)
			continue
		}
		v := req.Headers[k]
		lines = append(lines, "  -H '"+escapeSingleQuote(k+": "+v)+"'")
	}

	if req.Body != "" {
		lines = append(lines, "  -d '"+escapeSingleQuote(req.Body)+"'")
	}
	for _, key := range slices.Sorted(maps.Keys(opts.form)) {
		// cURL expects the field name to be encoded and encodes the value itself.
		field := url.QueryEscape(key) + "=" + opts.form.Get(key)
		lines = append(lines, "  --data-urlencode '"+escapeSingleQuote(field)+"'")
	}

	// Append " \" to all lines except the last
	result := make([]string, len(lines))
	for i, line := range lines {
		if i < len(lines)-1 {
			// Lines that already end with " \" (method line) stay as-is;
			// other lines need the continuation appended.
			if !strings.HasSuffix(line, "\\") {
				result[i] = line + " \\"
			} else {
				result[i] = line
			}
		} else {
			// Last line: strip any trailing " \" that might have been added
			result[i] = strings.TrimSuffix(line, " \\")
		}
	}

	return strings.Join(result, "\n")
}

// escapeSingleQuote replaces ' with '\” for use inside single-quoted shell strings.
func escapeSingleQuote(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}
