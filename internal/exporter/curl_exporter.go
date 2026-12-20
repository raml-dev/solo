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
	formArgs     []string
	urlVariable  string
	captureToken bool
}

const (
	basicPlaceholder  = "Basic <BASE64_CREDENTIALS>"
	bearerPlaceholder = "Bearer <ACCESS_TOKEN>"
)

// GenerateCurl renders a resolved HTTP request and its OAuth token request, when needed.
func GenerateCurl(req CurlExportRequest) string {
	req, useOAuth := prepareCurlAuthorization(req)
	requestCurl := renderCurl(req, curlRenderOptions{})
	assignments := curlAuthorizationAssignments(req)
	if !useOAuth {
		return withCurlAssignments(assignments, requestCurl)
	}

	tokenRequest, tokenOptions, tokenAssignments := prepareCurlTokenRequest(*req.Auth)
	tokenPath := strconv.Quote(auth.TokenResponsePath(*req.Auth))
	preview := strings.Join([]string{
		"# 1. Fill in the token request variables and run this command.",
		renderCurl(tokenRequest, tokenOptions),
		"",
		"# 2. Set ACCESS_TOKEN to the value at " + tokenPath + " before running this command.",
		requestCurl,
	}, "\n")
	return withCurlAssignments(append(tokenAssignments, assignments...), preview)
}

// GenerateCurlScript renders an OAuth export that fetches its own access token.
func GenerateCurlScript(req CurlExportRequest) (string, error) {
	req, useOAuth := prepareCurlAuthorization(req)
	if !useOAuth {
		return withCurlAssignments(curlAuthorizationAssignments(req), renderCurl(req, curlRenderOptions{})), nil
	}

	tokenPath := auth.TokenResponsePath(*req.Auth)
	if !curlScriptTokenPath.MatchString(tokenPath) {
		return "", fmt.Errorf("cannot download an automatic OAuth script for token path %q; use a dotted path such as access_token or data.0.token, or copy the preview", tokenPath)
	}
	tokenRequest, tokenOptions, assignments := prepareCurlTokenRequest(*req.Auth)
	tokenOptions.captureToken = true
	tokenCurl := renderCurl(tokenRequest, tokenOptions)
	requestCurl := renderCurl(req, curlRenderOptions{})
	variableBlock := ""
	if len(assignments) > 0 {
		variableBlock = "# Fill in these placeholders before running this script.\n" +
			withCurlAssignments(assignments, "")
	}

	return fmt.Sprintf(`#!/bin/sh

%sif ! command -v jq >/dev/null 2>&1; then
  printf '%%s\n' 'OAuth token extraction requires jq.' >&2
  exit 1
fi

if ! token_response=$(
%s
); then
  printf '%%s\n' 'The OAuth token request failed.' >&2
  exit 1
fi

if ! ACCESS_TOKEN=$(printf '%%s' "$token_response" | jq -ers --arg path '%s' '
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
`, variableBlock, tokenCurl, tokenPath, requestCurl), nil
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
			req.Headers[key] = basicPlaceholder
		case "bearer":
			req.Headers[key] = bearerPlaceholder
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
		req.Headers["Authorization"] = bearerPlaceholder
	}

	return req, mode == collection.AuthModeOAuth2
}

func prepareCurlTokenRequest(config collection.AuthConfiguration) (CurlExportRequest, curlRenderOptions, []string) {
	var opts curlRenderOptions
	var assignments []string
	if strings.TrimSpace(config.TokenURL) == "" {
		opts.urlVariable = "TOKEN_URL"
		assignments = append(assignments, "TOKEN_URL='<TOKEN_URL>'")
	}
	usedNames := make(map[string]bool)
	form := auth.TokenRequestForm(config.Template)
	for _, key := range slices.Sorted(maps.Keys(form)) {
		// cURL expects the field name to be encoded and encodes the value itself.
		field := url.QueryEscape(key) + "="
		value := form.Get(key)
		// The template allows arbitrary parameters. Only export known public literal values.
		switch key {
		case "grant_type", "client_id", "scope":
			if !strings.Contains(value, "{{") {
				opts.formArgs = append(opts.formArgs, "'"+escapeSingleQuote(field+value)+"'")
				continue
			}
		}
		placeholder := curlPlaceholderCharacters.ReplaceAllString(strings.ToUpper(key), "_")
		if placeholder == "" {
			placeholder = "VALUE"
		}
		name := placeholder
		switch key {
		case "grant_type", "client_id", "scope", "client_secret":
		default:
			// Provider-specific fields must not overwrite variables such as PATH or ACCESS_TOKEN.
			name = "OAUTH_" + placeholder
		}
		base := name
		for suffix := 2; usedNames[name]; suffix++ {
			name = fmt.Sprintf("%s_%d", base, suffix)
		}
		usedNames[name] = true
		assignments = append(assignments, name+"='<"+name+">'")
		opts.formArgs = append(opts.formArgs, "\""+field+shellVariable(name)+"\"")
	}
	return CurlExportRequest{
		Method:  auth.TokenRequestMethod,
		URL:     config.TokenURL,
		Headers: map[string]string{"Content-Type": auth.TokenRequestContentType},
	}, opts, assignments
}

func curlAuthorizationAssignments(req CurlExportRequest) []string {
	assignments := make(map[string]bool)
	for key, value := range req.Headers {
		if !strings.EqualFold(key, "Authorization") {
			continue
		}
		switch value {
		case basicPlaceholder:
			assignments["BASE64_CREDENTIALS='<BASE64_CREDENTIALS>'"] = true
		case bearerPlaceholder:
			assignments["ACCESS_TOKEN='<your access token>'"] = true
		}
	}
	return slices.Sorted(maps.Keys(assignments))
}

func withCurlAssignments(assignments []string, command string) string {
	if len(assignments) > 0 {
		return strings.Join(assignments, "\n") + "\n\n" + command
	}
	return command
}

// Header keys are sorted alphabetically for deterministic output.
// Single quotes inside URL, header values, and body are escaped with the '\” technique.
func renderCurl(req CurlExportRequest, opts curlRenderOptions) string {
	command := "curl"
	indent := ""
	if opts.captureToken {
		command += " --disable --fail --silent --show-error"
		indent = "  "
	}
	urlArg := "'" + escapeSingleQuote(req.URL) + "'"
	if opts.urlVariable != "" {
		urlArg = "\"" + shellVariable(opts.urlVariable) + "\""
	}
	lines := []string{command, "  -X " + req.Method, "  " + urlArg}

	// Sort header keys for deterministic output
	keys := make([]string, 0, len(req.Headers))
	for k := range req.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		v := req.Headers[k]
		if strings.EqualFold(k, "Authorization") {
			switch v {
			case bearerPlaceholder:
				lines = append(lines, "  -H \""+k+": Bearer "+shellVariable("ACCESS_TOKEN")+"\"")
				continue
			case basicPlaceholder:
				lines = append(lines, "  -H \""+k+": Basic "+shellVariable("BASE64_CREDENTIALS")+"\"")
				continue
			}
		}
		lines = append(lines, "  -H '"+escapeSingleQuote(k+": "+v)+"'")
	}

	if req.Body != "" {
		lines = append(lines, "  -d '"+escapeSingleQuote(req.Body)+"'")
	}
	for _, argument := range opts.formArgs {
		lines = append(lines, "  --data-urlencode "+argument)
	}

	return indent + strings.Join(lines, " \\\n"+indent)
}

func shellVariable(name string) string {
	return "$" + "{" + name + "}"
}

// escapeSingleQuote replaces ' with '\” for use inside single-quoted shell strings.
func escapeSingleQuote(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}
