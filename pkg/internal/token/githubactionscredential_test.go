package token

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewGithubActionsCredential(t *testing.T) {
	t.Run("valid options", func(t *testing.T) {
		opts := &Options{
			ClientID: "test-client-id",
			TenantID: "test-tenant-id",
		}

		cred, err := newGithubActionsCredential(opts)
		assert.NoError(t, err)
		assert.NotNil(t, cred)
		assert.Equal(t, "GithubActionsCredential", cred.Name())
	})

	t.Run("missing client ID", func(t *testing.T) {
		opts := &Options{
			TenantID: "test-tenant-id",
		}

		cred, err := newGithubActionsCredential(opts)
		assert.Error(t, err)
		assert.Nil(t, cred)
		assert.Equal(t, "client ID cannot be empty", err.Error())
	})

	t.Run("missing tenant ID", func(t *testing.T) {
		opts := &Options{
			ClientID: "test-client-id",
		}

		cred, err := newGithubActionsCredential(opts)
		assert.Error(t, err)
		assert.Nil(t, cred)
		assert.Equal(t, "tenant ID cannot be empty", err.Error())
	})
}

func TestGetGitHubToken(t *testing.T) {
	t.Setenv(actionsIDTokenRequestToken, "test-token")

	t.Run("valid token", func(t *testing.T) {
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method)
			assert.Equal(t, "/token", r.URL.Path)
			assert.Equal(t, url.Values{
				"audience": {azureADAudience},
				"existing": {"one+two"},
				"repeat":   {"first", "second"},
			}, r.URL.Query())
			assert.Equal(t, "bearer test-token", r.Header.Get("Authorization"))
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			assert.Equal(t, "application/json; api-version=2.0", r.Header.Get("Accept"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"value":"TEST_ACCESS_TOKEN","extra":"ignored"}`)
		}))
		defer ts.Close()

		t.Setenv(actionsIDTokenRequestURL, ts.URL+"/token?existing=one%2Btwo&repeat=first&repeat=second&audience=old&audience=older")

		token, err := getGitHubTokenWithTransport(context.Background(), ts.Client().Transport)
		require.NoError(t, err)
		assert.Equal(t, "TEST_ACCESS_TOKEN", token)
	})

	for _, tt := range []struct {
		name     string
		response string
		wantErr  string
	}{
		{"empty token", `{"value":""}`, "github actions ID token is empty"},
		{"missing token", `{"invalid":"response"}`, "github actions ID token is empty"},
		{"invalid JSON", `response-secret`, "unable to decode github actions ID token response"},
		{"invalid token type", `{"value":{"response-secret":true}}`, "unable to decode github actions ID token response"},
		{"trailing data", `{"value":"response-secret"}response-secret`, "unable to decode github actions ID token response"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tt.response)
			}))
			defer ts.Close()
			t.Setenv(actionsIDTokenRequestURL, ts.URL+"?secret=query-secret")

			token, err := getGitHubTokenWithTransport(context.Background(), ts.Client().Transport)
			require.EqualError(t, err, tt.wantErr)
			assert.Empty(t, token)
		})
	}
}

func TestGetGitHubTokenMissingEnvironment(t *testing.T) {
	for _, missing := range []string{actionsIDTokenRequestToken, actionsIDTokenRequestURL} {
		t.Run(missing, func(t *testing.T) {
			t.Setenv(actionsIDTokenRequestToken, "test-token")
			t.Setenv(actionsIDTokenRequestURL, "https://example.com")
			t.Setenv(missing, "")

			token, err := getGitHubToken(context.Background())
			require.EqualError(t, err, "ACTIONS_ID_TOKEN_REQUEST_TOKEN or ACTIONS_ID_TOKEN_REQUEST_URL is not set")
			assert.Empty(t, token)
		})
	}
}

func TestGetGitHubTokenInvalidURL(t *testing.T) {
	t.Setenv(actionsIDTokenRequestToken, "request-secret")
	for _, rawURL := range []string{
		"http://example.com", "/relative", "//example.com/token", "https:opaque",
		"https:///token", "https://:443/token", "https://example.com#fragment", "https://example.com#",
		"https://user:password-secret@example.com", "https://example.com/%zz",
		"https://example.com?secret=%zz", "https://example.com?secret=one;two",
		"https://example.com:invalid", "https://example.com:0", "https://example.com:65536",
		"https://example.com:", "https://[invalid]", "https://[127.0.0.1]", "https://[::1",
		"https://-invalid.example.com", "https://invalid_.example.com", "https://example..com",
		"https://" + strings.Repeat("a", 64) + ".com",
		"https://" + strings.Repeat(strings.Repeat("a", 63)+".", 4) + "com",
		" https://example.com", "https://example.com/\nrequest-secret",
	} {
		t.Run(rawURL, func(t *testing.T) {
			t.Setenv(actionsIDTokenRequestURL, rawURL)
			called := false
			transport := githubActionsRoundTripper(func(_ *http.Request) (*http.Response, error) {
				called = true
				return nil, errors.New("transport-secret")
			})

			token, err := getGitHubTokenWithTransport(context.Background(), transport)
			require.EqualError(t, err, "ACTIONS_ID_TOKEN_REQUEST_URL must be an absolute HTTPS URL with a valid host and no userinfo or fragment")
			assert.Empty(t, token)
			assert.False(t, called, "invalid URLs must be rejected before using the transport")
		})
	}
}

func TestGithubActionsTokenRequestURL(t *testing.T) {
	for _, rawURL := range []string{
		"https://example.com/token", "https://Example.COM./token", "https://localhost/token",
		"https://127.0.0.1:443/token", "https://[::1]:443/token",
		"https://[fe80::1%25zone]:443/token", "https://example.com:65535/token",
	} {
		t.Run(rawURL, func(t *testing.T) {
			u, err := githubActionsTokenRequestURL(rawURL)
			require.NoError(t, err)
			assert.Equal(t, "/token", u.Path)
			assert.Equal(t, azureADAudience, u.Query().Get("audience"))
		})
	}
}

func TestGetGitHubTokenRedirects(t *testing.T) {
	t.Setenv(actionsIDTokenRequestToken, "test-token")
	var redirected atomic.Int32
	destination := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
	}))
	defer destination.Close()

	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, sameOrigin := range []bool{false, true} {
			t.Run(strconv.Itoa(status)+"/same-origin="+strconv.FormatBool(sameOrigin), func(t *testing.T) {
				ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/token" {
						redirected.Add(1)
						return
					}
					location := destination.URL + "/redirected?secret=redirect-secret"
					if sameOrigin {
						location = "/redirected?secret=redirect-secret"
					}
					http.Redirect(w, r, location, status)
				}))
				defer ts.Close()
				t.Setenv(actionsIDTokenRequestURL, ts.URL+"/token")

				token, err := getGitHubTokenWithTransport(context.Background(), ts.Client().Transport)
				require.EqualError(t, err, "github actions ID token request failed with status code: "+strconv.Itoa(status))
				assert.Empty(t, token)
				assert.Zero(t, redirected.Load())
			})
		}
	}
}

func TestGetGitHubTokenBodyLimits(t *testing.T) {
	t.Setenv(actionsIDTokenRequestToken, "test-token")
	valid := `{"value":"TEST_ACCESS_TOKEN"}`
	for _, tt := range []struct {
		name      string
		status    int
		response  string
		wantBytes int
		wantErr   string
	}{
		{"at limit", http.StatusOK, valid + strings.Repeat(" ", githubActionsMaxResponseSize-len(valid)), githubActionsMaxResponseSize, ""},
		{"oversized trailing data", http.StatusOK, valid + strings.Repeat(" ", githubActionsMaxResponseSize), githubActionsMaxResponseSize + 1, "github actions ID token response is too large"},
		{"oversized token", http.StatusOK, `{"value":"` + strings.Repeat("x", githubActionsMaxResponseSize) + `"}`, githubActionsMaxResponseSize + 1, "github actions ID token response is too large"},
		{"error body not read", http.StatusForbidden, strings.Repeat("response-secret", githubActionsMaxResponseSize), 0, "github actions ID token request failed with status code: 403"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Secret", "header-secret")
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.response)
			}))
			defer ts.Close()
			t.Setenv(actionsIDTokenRequestURL, ts.URL+"?secret=query-secret")
			var body *githubActionsCountingBody
			transport := githubActionsRoundTripper(func(req *http.Request) (*http.Response, error) {
				resp, err := ts.Client().Transport.RoundTrip(req)
				if err == nil {
					body = &githubActionsCountingBody{ReadCloser: resp.Body}
					resp.Body = body
				}
				return resp, err
			})

			token, err := getGitHubTokenWithTransport(context.Background(), transport)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.Empty(t, token)
			} else {
				require.NoError(t, err)
				assert.Equal(t, "TEST_ACCESS_TOKEN", token)
			}
			require.NotNil(t, body)
			assert.Equal(t, tt.wantBytes, body.bytesRead)
			assert.True(t, body.closed)
		})
	}
}

func TestGetGitHubTokenRequestErrors(t *testing.T) {
	t.Setenv(actionsIDTokenRequestToken, "test-token")
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Secret", "header-secret")
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"value":"response-secret"}`)
	}))
	defer ts.Close()
	t.Setenv(actionsIDTokenRequestURL, ts.URL+"?secret=query-secret")

	t.Run("untrusted TLS certificate", func(t *testing.T) {
		token, err := getGitHubToken(context.Background())
		require.EqualError(t, err, "github actions ID token request failed")
		assert.Empty(t, token)
	})
	t.Run("truncated body", func(t *testing.T) {
		token, err := getGitHubTokenWithTransport(context.Background(), ts.Client().Transport)
		require.EqualError(t, err, "github actions ID token request failed")
		assert.Empty(t, token)
	})
	t.Run("invalid authorization header", func(t *testing.T) {
		t.Setenv(actionsIDTokenRequestToken, "request-secret\ninvalid")
		token, err := getGitHubTokenWithTransport(context.Background(), ts.Client().Transport)
		require.EqualError(t, err, "github actions ID token request failed")
		assert.Empty(t, token)
	})
	t.Run("transport error", func(t *testing.T) {
		transport := githubActionsRoundTripper(func(_ *http.Request) (*http.Response, error) {
			return nil, errors.New("transport-secret")
		})
		token, err := getGitHubTokenWithTransport(context.Background(), transport)
		require.EqualError(t, err, "github actions ID token request failed")
		assert.Empty(t, token)
	})
}

func TestGetGitHubTokenContext(t *testing.T) {
	t.Setenv(actionsIDTokenRequestToken, "test-token")
	t.Run("canceled context", func(t *testing.T) {
		t.Setenv(actionsIDTokenRequestURL, "https://example.com")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		token, err := getGitHubToken(ctx)
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, token)
	})
	for _, body := range []bool{false, true} {
		t.Run("deadline/body="+strconv.FormatBool(body), func(t *testing.T) {
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if body {
					_, _ = io.WriteString(w, `{"value":"`)
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer ts.Close()
			t.Setenv(actionsIDTokenRequestURL, ts.URL+"?secret=query-secret")
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancel()

			start := time.Now()
			token, err := getGitHubTokenWithTransport(ctx, ts.Client().Transport)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.NotContains(t, err.Error(), "query-secret")
			assert.Empty(t, token)
			assert.Less(t, time.Since(start), 2*time.Second)
		})
	}
}

func TestGetGitHubTokenClientTimeout(t *testing.T) {
	t.Setenv(actionsIDTokenRequestToken, "test-token")
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"value":"`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer ts.Close()
	t.Setenv(actionsIDTokenRequestURL, ts.URL+"?secret=query-secret")
	ctx, cancel := context.WithTimeout(context.Background(), githubActionsRequestTimeout+5*time.Second)
	defer cancel()

	start := time.Now()
	token, err := getGitHubTokenWithTransport(ctx, ts.Client().Transport)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), "query-secret")
	assert.Empty(t, token)
	assert.NoError(t, ctx.Err(), "the client timeout must expire before the caller's deadline")
	assert.Less(t, time.Since(start), githubActionsRequestTimeout+2*time.Second)
}

type githubActionsRoundTripper func(*http.Request) (*http.Response, error)

func (f githubActionsRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type githubActionsCountingBody struct {
	io.ReadCloser
	bytesRead int
	closed    bool
}

func (b *githubActionsCountingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.bytesRead += n
	return n, err
}

func (b *githubActionsCountingBody) Close() error {
	b.closed = true
	return b.ReadCloser.Close()
}
