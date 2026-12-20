package lsp_test

import (
	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
	"www.velocidex.com/golang/velociraptor/services/lsp"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// When a document that is already open changes to text that doesn't
// parse, the server keeps the old analysis for completion. The
// diagnostics and line index must still come from the new text.
func (self *LSPTestSuite) TestReopenWithSyntaxError() {
	lsp_service := lsp.NewLSPServer(self.ConfigObj).(*lsp.LSPServer)

	doc := uri.URI("file:///reopen")
	valid := "SELECT * FROM scope()"
	broken := "LET X = 1\nSELECT *"

	open := func(text string) []*protocol.Diagnostic {
		diagnostics, err := lsp_service.DidOpen(self.Ctx,
			&protocol.DidOpenTextDocumentParams{
				TextDocument: protocol.TextDocumentItem{
					URI:  doc,
					Text: text,
				},
			})
		assert.NoError(self.T(), err)
		return diagnostics
	}

	assert.Equal(self.T(), 0, len(open(valid)))

	// Reopening with broken text must report the syntax error, the
	// same as checking the broken text on its own.
	diagnostics := open(broken)
	expected, err := lsp_service.Validate(self.Ctx,
		&lsp.ValidateParams{Text: broken})
	assert.NoError(self.T(), err)
	assert.True(self.T(), len(expected) > 0)
	assert.Equal(self.T(), lsp.DumpProtool(expected),
		lsp.DumpProtool(diagnostics))

	// The cached document's line index must match the new text.
	cached, err := lsp_service.GetDoc(self.Ctx, doc)
	assert.NoError(self.T(), err)

	fresh, err := lsp.NewDocument(self.Ctx, self.ConfigObj, doc, broken)
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), fresh.FullRange(), cached.FullRange())
}
