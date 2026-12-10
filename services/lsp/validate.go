package lsp

import (
	"context"

	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

// ValidateParams is the request for the stateless ValidateOp.
type ValidateParams struct {
	// The VQL to check.
	Text string `json:"text"`
}

// The URI given to the throwaway document. It is never stored, so
// concurrent callers can't collide on it.
const validateURI = uri.URI("vql://validate")

// Validate checks a VQL query in a single call without caching a
// document on the server. It runs the same verifier as DidOpen, so
// it reports the same diagnostics: syntax errors, unknown plugins,
// functions and artifacts, and bad or missing arguments.
//
// This is meant for API clients such as agents and the MCP server
// that want to check a query before running it, and have no use for
// the editor features that need an open document.
//
// A valid query returns an empty list.
func (self *LSPServer) Validate(
	ctx context.Context,
	params *ValidateParams) ([]*protocol.Diagnostic, error) {

	document, err := NewDocument(
		ctx, self.config_obj, validateURI, params.Text)
	if err != nil {
		return nil, err
	}

	diagnostics := document.Diagnostics()
	if diagnostics == nil {
		diagnostics = []*protocol.Diagnostic{}
	}
	return diagnostics, nil
}
