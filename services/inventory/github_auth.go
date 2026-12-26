package inventory

import (
	"net/http"
	"os"
	"strings"
)

// getGithubToken returns the GitHub personal access token from the
// standard GITHUB_TOKEN or GH_TOKEN environment variables.
func getGithubToken() string {
	for _, env_name := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if token := strings.TrimSpace(os.Getenv(env_name)); token != "" {
			return token
		}
	}
	return ""
}

// isGithubAuthHost returns true only for HTTPS requests targeting
// official GitHub API or release hosts so tokens are never leaked to
// third-party domains or sent over plaintext HTTP.
func isGithubAuthHost(req *http.Request) bool {
	if req == nil || req.URL == nil {
		return false
	}
	if !strings.EqualFold(req.URL.Scheme, "https") {
		return false
	}
	host := strings.ToLower(req.URL.Hostname())
	return host == "api.github.com" || host == "github.com"
}

// applyGithubAuthHeader attaches a Bearer token from GITHUB_TOKEN or
// GH_TOKEN when the request targets api.github.com or github.com over
// HTTPS. Existing Authorization headers are left untouched.
func applyGithubAuthHeader(req *http.Request) {
	if !isGithubAuthHost(req) {
		return
	}
	token := getGithubToken()
	if token == "" {
		return
	}
	if req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if strings.EqualFold(req.URL.Hostname(), "api.github.com") &&
		req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
}
