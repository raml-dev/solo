// Copyright 2026-present raml-dev
// SPDX-License-Identifier: AGPL-3.0-only

package exporter

import (
	"os/exec"
	"solo/internal/collection"
	"strings"
	"testing"
)

func TestGenerateCurl(t *testing.T) {
	tests := []struct {
		name          string
		input         CurlExportRequest
		wantFragments []string // all must be present in output
		wantAbsent    []string // none must be present in output
	}{
		{
			name: "simple_get",
			input: CurlExportRequest{
				Method: "GET",
				URL:    "https://api.example.com/users",
			},
			wantFragments: []string{
				"curl \\",
				"-X GET",
				"'https://api.example.com/users'",
			},
			wantAbsent: []string{"-d"},
		},
		{
			name: "post_with_json_body",
			input: CurlExportRequest{
				Method:  "POST",
				URL:     "https://api.example.com/users",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    `{"name":"Alice"}`,
			},
			wantFragments: []string{
				"-X POST",
				"-H 'Content-Type: application/json'",
				`-d '{"name":"Alice"}'`,
			},
		},
		{
			name: "multiple_headers_sorted",
			input: CurlExportRequest{
				Method: "GET",
				URL:    "https://api.example.com/x",
				Headers: map[string]string{
					"Z-Last":   "z",
					"A-First":  "a",
					"M-Middle": "m",
				},
			},
			wantFragments: []string{
				"-H 'A-First: a'",
				"-H 'M-Middle: m'",
				"-H 'Z-Last: z'",
			},
		},
		{
			name: "cookie_header",
			input: CurlExportRequest{
				Method:  "GET",
				URL:     "https://api.example.com/dash",
				Headers: map[string]string{"Cookie": "session=abc; token=xyz"},
			},
			wantFragments: []string{
				"-H 'Cookie: session=abc; token=xyz'",
			},
		},
		{
			name: "body_with_single_quote",
			input: CurlExportRequest{
				Method: "POST",
				URL:    "https://api.example.com/x",
				Body:   `it's here`,
			},
			wantFragments: []string{
				`-d 'it'\''s here'`,
			},
		},
		{
			name: "url_with_single_quote",
			input: CurlExportRequest{
				Method: "GET",
				URL:    "https://api.example.com/path?q=it's",
			},
			wantFragments: []string{
				`'https://api.example.com/path?q=it'\''s'`,
			},
		},
		{
			name: "no_body",
			input: CurlExportRequest{
				Method: "DELETE",
				URL:    "https://api.example.com/users/1",
			},
			wantAbsent: []string{"-d"},
		},
		{
			name: "no_headers",
			input: CurlExportRequest{
				Method: "GET",
				URL:    "https://api.example.com/ping",
			},
			wantAbsent: []string{"-H"},
		},
		{
			name: "header_value_with_single_quote",
			input: CurlExportRequest{
				Method:  "GET",
				URL:     "https://api.example.com/x",
				Headers: map[string]string{"X-Note": "it's fine"},
			},
			wantFragments: []string{
				`-H 'X-Note: it'\''s fine'`,
			},
		},
		{
			name: "empty_body_not_included",
			input: CurlExportRequest{
				Method: "POST",
				URL:    "https://api.example.com/x",
				Body:   "",
			},
			wantAbsent: []string{"-d"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GenerateCurl(tt.input)

			for _, frag := range tt.wantFragments {
				if !strings.Contains(got, frag) {
					t.Errorf("expected output to contain %q\nfull output:\n%s", frag, got)
				}
			}
			for _, frag := range tt.wantAbsent {
				if strings.Contains(got, frag) {
					t.Errorf("expected output NOT to contain %q\nfull output:\n%s", frag, got)
				}
			}
		})
	}
}

func TestGenerateCurl_Deterministic(t *testing.T) {
	req := CurlExportRequest{
		Method: "POST",
		URL:    "https://api.example.com/users",
		Headers: map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer tok",
			"X-Request-Id":  "123",
		},
		Body: `{"name":"Alice"}`,
	}

	first := GenerateCurl(req)
	for i := 0; i < 20; i++ {
		if got := GenerateCurl(req); got != first {
			t.Fatalf("non-deterministic output on iteration %d\nfirst:\n%s\ngot:\n%s", i, first, got)
		}
	}
}

func TestGenerateCurl_Authentication(t *testing.T) {
	oauth := &collection.AuthConfiguration{
		Enabled:   true, // Legacy requests have no explicit mode.
		TokenURL:  "https://auth.example.com/token",
		TokenPath: "result.token",
		Template: map[string]string{
			"grant_type":    "client_credentials",
			"scope":         "read write+logs",
			"client_secret": "literal-secret",
			"vendor-key":    "{{session_secret}}",
			"vendor_key":    "another-secret",
		},
	}

	tests := []struct {
		name         string
		auth         *collection.AuthConfiguration
		header       string
		want         []string
		wantAbsent   []string
		commandCount int
	}{
		{
			name: "native bearer",
			auth: &collection.AuthConfiguration{
				Mode:        collection.AuthModeBearer,
				BearerToken: "live-token",
			},
			want:         []string{"ACCESS_TOKEN='<your access token>'\n\ncurl", `-H "Authorization: Bearer ${ACCESS_TOKEN}"`},
			wantAbsent:   []string{"live-token"},
			commandCount: 1,
		},
		{
			name:         "explicit basic skips native oauth",
			auth:         oauth,
			header:       "basic dXNlcjpwYXNz",
			want:         []string{"BASE64_CREDENTIALS='<BASE64_CREDENTIALS>'\n\ncurl", `-H "authorization: Basic ${BASE64_CREDENTIALS}"`},
			wantAbsent:   []string{"dXNlcjpwYXNz", oauth.TokenURL, "ACCESS_TOKEN"},
			commandCount: 1,
		},
		{
			name:         "explicit bearer skips native oauth",
			auth:         oauth,
			header:       "Bearer live-token",
			want:         []string{"ACCESS_TOKEN='<your access token>'\n\ncurl", `-H "authorization: Bearer ${ACCESS_TOKEN}"`},
			wantAbsent:   []string{"live-token", oauth.TokenURL},
			commandCount: 1,
		},
		{
			name:         "other explicit authorization skips native oauth",
			auth:         oauth,
			header:       "Custom credential",
			want:         []string{"authorization: Custom credential"},
			wantAbsent:   []string{oauth.TokenURL},
			commandCount: 1,
		},
		{
			name:   "blank explicit authorization allows oauth",
			auth:   oauth,
			header: " ",
			want: []string{
				"-X POST",
				oauth.TokenURL,
				"Content-Type: application/x-www-form-urlencoded",
				"--data-urlencode 'grant_type=client_credentials'",
				"--data-urlencode 'scope=read write+logs'",
				"CLIENT_SECRET='<CLIENT_SECRET>'\nOAUTH_VENDOR_KEY='<OAUTH_VENDOR_KEY>'\nOAUTH_VENDOR_KEY_2='<OAUTH_VENDOR_KEY_2>'\nACCESS_TOKEN='<your access token>'\n\n",
				`--data-urlencode "client_secret=${CLIENT_SECRET}"`,
				`--data-urlencode "vendor-key=${OAUTH_VENDOR_KEY}"`,
				`--data-urlencode "vendor_key=${OAUTH_VENDOR_KEY_2}"`,
				`value at "result.token"`,
				`-H "Authorization: Bearer ${ACCESS_TOKEN}"`,
			},
			wantAbsent:   []string{"authorization: ", "literal-secret", "{{session_secret}}", "another-secret"},
			commandCount: 2,
		},
		{
			name:         "oauth with default token path",
			auth:         &collection.AuthConfiguration{Mode: collection.AuthModeOAuth2},
			want:         []string{"TOKEN_URL='<TOKEN_URL>'", `"${TOKEN_URL}"`, `value at "access_token"`},
			commandCount: 2,
		},
	}

	const apiURL = "https://api.example.com/resource"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			headers := map[string]string{"authorization": tt.header}
			got := GenerateCurl(CurlExportRequest{
				Method:  "GET",
				URL:     apiURL,
				Headers: headers,
				Auth:    tt.auth,
			})
			if count := strings.Count(got, "curl \\\n"); count != tt.commandCount {
				t.Errorf("got %d commands, want %d\n%s", count, tt.commandCount, got)
			}
			for _, fragment := range tt.want {
				if !strings.Contains(got, fragment) {
					t.Errorf("expected %q in output\n%s", fragment, got)
				}
			}
			for _, fragment := range tt.wantAbsent {
				if strings.Contains(got, fragment) {
					t.Errorf("unexpected %q in output\n%s", fragment, got)
				}
			}
			if tt.auth == oauth && tt.commandCount == 2 &&
				strings.Index(got, oauth.TokenURL) >= strings.Index(got, apiURL) {
				t.Errorf("expected the token command before the API command\n%s", got)
			}
			if len(headers) != 1 || headers["authorization"] != tt.header {
				t.Errorf("export modified input headers: %v", headers)
			}
		})
	}
}

func TestGenerateCurlScript_OAuth(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is unavailable")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is unavailable")
	}

	// Use a shell function to exercise token extraction without making network requests.
	const fakeCurl = `
curl() {
  for argument do
    case "$argument" in
      https://auth.example.com/token)
        for field do
          if [ "$field" = "client_secret=$EXPECTED_SECRET" ]; then
            printf '%s' "$TOKEN_RESPONSE"
            return "$TOKEN_STATUS"
          fi
        done
        return 2
        ;;
      'Authorization: Bearer '*)
        printf '%s\n' "$argument"
        ;;
    esac
  done
}
`
	tests := []struct {
		name        string
		path        string
		response    string
		tokenStatus string
		want        string
	}{
		{
			name:        "default path",
			response:    `{"access_token":"hello-123"}`,
			tokenStatus: "0",
			want:        "Authorization: Bearer hello-123",
		},
		{
			name:        "custom path through an array",
			path:        "data.0.token",
			response:    `{"data":[{"token":"nested-token"}]}`,
			tokenStatus: "0",
			want:        "Authorization: Bearer nested-token",
		},
		{
			name:        "token request fails despite a token in the response",
			response:    `{"access_token":"must-not-send"}`,
			tokenStatus: "22",
		},
		{
			name:        "missing token",
			response:    `{"error":"missing token"}`,
			tokenStatus: "0",
		},
		{
			name:        "malformed response",
			response:    `{"access_token":"incomplete`,
			tokenStatus: "0",
		},
		{
			name:        "invalid token",
			response:    `{"access_token":"bad\nheader"}`,
			tokenStatus: "0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			script, err := GenerateCurlScript(CurlExportRequest{
				Method: "GET",
				URL:    "https://api.example.com/resource",
				Auth: &collection.AuthConfiguration{
					Mode:      collection.AuthModeOAuth2,
					TokenURL:  "https://auth.example.com/token",
					TokenPath: tt.path,
					Template:  map[string]string{"client_secret": "secret-from-solo"},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(script, "\n  curl --disable --fail --silent --show-error") ||
				!strings.Contains(script, `-H "Authorization: Bearer ${ACCESS_TOKEN}"`) ||
				strings.Contains(script, "secret-from-solo") {
				t.Fatalf("unexpected OAuth shell script format\n%s", script)
			}
			const secret = `demo '$secret & more`
			script = strings.Replace(script, "'<CLIENT_SECRET>'", "'"+escapeSingleQuote(secret)+"'", 1)
			cmd := exec.Command(sh, "-c", fakeCurl+script)
			cmd.Env = append(cmd.Environ(), "TOKEN_RESPONSE="+tt.response, "TOKEN_STATUS="+tt.tokenStatus, "EXPECTED_SECRET="+secret)
			output, err := cmd.CombinedOutput()
			got := strings.TrimSpace(string(output))
			if tt.want == "" {
				if err == nil || strings.Contains(got, "Authorization:") {
					t.Fatalf("expected the script to exit without calling the API, got %q (%v)", got, err)
				}
			} else if err != nil || got != tt.want {
				t.Fatalf("got %q (%v), want %q", got, err, tt.want)
			}
		})
	}
}

func TestGenerateCurlScript_UnsupportedTokenPath(t *testing.T) {
	req := CurlExportRequest{
		Method: "GET",
		URL:    "https://api.example.com/resource",
		Auth: &collection.AuthConfiguration{
			Mode:      collection.AuthModeOAuth2,
			TokenPath: "data.#(kind==\"access\").token",
		},
	}
	if _, err := GenerateCurlScript(req); err == nil {
		t.Fatal("expected an unsupported token path error")
	}
	req.Headers = map[string]string{"Authorization": "Basic explicit-credentials"}
	got, err := GenerateCurlScript(req)
	if err != nil || got != GenerateCurl(req) {
		t.Fatalf("expected the single-command export for explicit auth, got %q (%v)", got, err)
	}
}

func TestGenerateCurl_MultilineFormat(t *testing.T) {
	req := CurlExportRequest{
		Method:  "POST",
		URL:     "https://api.example.com/users",
		Headers: map[string]string{"Content-Type": "application/json"},
		Body:    `{"name":"Alice"}`,
	}

	got := GenerateCurl(req)
	lines := strings.Split(got, "\n")

	// All lines except the last must end with " \"
	for i, line := range lines[:len(lines)-1] {
		if !strings.HasSuffix(line, "\\") {
			t.Errorf("line %d should end with '\\', got: %q", i, line)
		}
	}

	// Last line must NOT end with " \"
	last := lines[len(lines)-1]
	if strings.HasSuffix(last, "\\") {
		t.Errorf("last line should not end with '\\', got: %q", last)
	}
}

func TestGenerateCurl_HeaderOrder(t *testing.T) {
	req := CurlExportRequest{
		Method: "GET",
		URL:    "https://api.example.com/x",
		Headers: map[string]string{
			"Z-Header": "z",
			"A-Header": "a",
			"M-Header": "m",
		},
	}

	got := GenerateCurl(req)
	posA := strings.Index(got, "A-Header")
	posM := strings.Index(got, "M-Header")
	posZ := strings.Index(got, "Z-Header")

	if posA < 0 || posM < 0 || posZ < 0 {
		t.Fatal("one or more headers not found in output")
	}
	if !(posA < posM && posM < posZ) {
		t.Errorf("headers not in alphabetical order: A=%d M=%d Z=%d\noutput:\n%s", posA, posM, posZ, got)
	}
}

func TestEscapeSingleQuote(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"no quotes", "no quotes"},
		{"it's", `it'\''s`},
		{"a'b'c", `a'\''b'\''c`},
		{"'''", `'\'''\'''\''`},
		{"", ""},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := escapeSingleQuote(tt.input)
			if got != tt.want {
				t.Errorf("escapeSingleQuote(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}
