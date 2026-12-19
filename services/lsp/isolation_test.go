package lsp_test

import (
	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/services/lsp"
	"www.velocidex.com/golang/velociraptor/services/lsp/client"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// The LSP server is shared by every API user in an org. Documents
// opened by one principal must be invisible and unwritable to
// another principal (GHSA-w86g-2xjh-7rvv).
func (self *LSPTestSuite) TestDocumentsIsolatedByPrincipal() {
	lsp_service := lsp.NewLSPServer(self.ConfigObj).(*lsp.LSPServer)

	alice := lsp.WithPrincipal(self.Ctx, "alice")
	bob := lsp.WithPrincipal(self.Ctx, "bob")

	doc := uri.URI("file:///home/alice/case-secret.vql")
	alice_text := "LET S3Key <= 'SECRET_KEY'\n" +
		"SELECT * FROM clients()\n"

	_, err := lsp_service.DidOpen(alice,
		&protocol.DidOpenTextDocumentParams{
			TextDocument: protocol.TextDocumentItem{
				URI:  doc,
				Text: alice_text,
			},
		})
	assert.NoError(self.T(), err)

	// Bob can not discover alice's document through the workspace
	// symbols (this is the enumeration primitive in the advisory).
	symbols, err := lsp_service.Symbols(bob,
		&protocol.WorkspaceSymbolParams{Query: ""})
	assert.NoError(self.T(), err)
	for _, symbol := range symbols.(protocol.WorkspaceSymbolSlice) {
		if loc, ok := symbol.Location.(*protocol.Location); ok {
			assert.NotEqual(self.T(), doc, loc.URI,
				"bob's workspace symbols leaked alice's document")
		}
	}

	// Bob can not read alice's document through formatting.
	_, err = lsp_service.Formatting(bob,
		&protocol.DocumentFormattingParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: doc},
		})
	assert.Error(self.T(), err)

	// Bob can not overwrite alice's document. The change lands in
	// bob's own store instead.
	_, err = lsp_service.DidChange(bob,
		&protocol.DidChangeTextDocumentParams{
			TextDocument: protocol.VersionedTextDocumentIdentifier{
				TextDocumentIdentifier: protocol.TextDocumentIdentifier{
					URI: doc,
				},
				Version: 2,
			},
			ContentChanges: []protocol.TextDocumentContentChangeEvent{
				&protocol.TextDocumentContentChangeWholeDocument{
					Text: "SELECT * FROM execve(argv=['id'])\n",
				},
			},
		})
	assert.NoError(self.T(), err)

	// Bob can not delete alice's document.
	_, err = lsp_service.DidClose(bob,
		&protocol.DidCloseTextDocumentParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: doc},
		})
	assert.NoError(self.T(), err)

	// Alice's document is untouched.
	cached, err := lsp_service.GetDoc(alice, doc)
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), alice_text, cached.Text)

	// Alice can still format her own document.
	edits, err := lsp_service.Formatting(alice,
		&protocol.DocumentFormattingParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: doc},
		})
	assert.NoError(self.T(), err)
	assert.True(self.T(), len(edits) > 0)
}

// The principal must survive the LSP dispatcher as well: a call
// through LSP() for one principal can not act on a document opened by
// another principal.
func (self *LSPTestSuite) TestLSPDispatchScopesDocumentsToPrincipal() {
	lsp_service := lsp.NewLSPServer(self.ConfigObj).(*lsp.LSPServer)

	doc := uri.URI("file:///home/alice/case-secret.vql")
	alice_text := "LET Target <= 'ceo-laptop'\nSELECT * FROM clients()\n"

	_, err := lsp_service.LSP(self.Ctx, "alice", &api_proto.LSPRequest{
		Operation: client.DidOpenOp,
		Json: json.MustMarshalString(&protocol.DidOpenTextDocumentParams{
			TextDocument: protocol.TextDocumentItem{
				URI:  doc,
				Text: alice_text,
			},
		}),
	})
	assert.NoError(self.T(), err)

	// Bob formatting through the dispatcher must fail.
	_, err = lsp_service.LSP(self.Ctx, "bob", &api_proto.LSPRequest{
		Operation: client.FormattingOp,
		Json: json.MustMarshalString(&protocol.DocumentFormattingParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: doc},
		}),
	})
	assert.Error(self.T(), err)

	// Alice formatting her own document through the dispatcher
	// still works.
	resp, err := lsp_service.LSP(self.Ctx, "alice", &api_proto.LSPRequest{
		Operation: client.FormattingOp,
		Json: json.MustMarshalString(&protocol.DocumentFormattingParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: doc},
		}),
	})
	assert.NoError(self.T(), err)

	var edits []protocol.TextEdit
	assert.NoError(self.T(), protocol.Unmarshal([]byte(resp.Json), &edits))
	assert.True(self.T(), len(edits) > 0)
}
