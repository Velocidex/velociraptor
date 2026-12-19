package lsp_test

import (
	"fmt"
	"sync"

	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/services/lsp"
	"www.velocidex.com/golang/velociraptor/services/lsp/client"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// Validate must report exactly what DidOpen reports for a fresh
// document. TestDidOpen's golden file already covers the content.
func (self *LSPTestSuite) TestValidateMatchesDidOpen() {
	lsp_service := lsp.NewLSPServer(self.ConfigObj).(*lsp.LSPServer)

	for idx, tc := range didOpenTC {
		opened, err := lsp_service.DidOpen(self.Ctx,
			&protocol.DidOpenTextDocumentParams{
				TextDocument: protocol.TextDocumentItem{
					URI: uri.URI(fmt.Sprintf(
						"file:///validate_match%d", idx)),
					Text: tc.Query,
				},
			})
		assert.NoError(self.T(), err)

		validated, err := lsp_service.Validate(self.Ctx,
			&lsp.ValidateParams{Text: tc.Query})
		assert.NoError(self.T(), err)

		if opened == nil {
			opened = []*protocol.Diagnostic{}
		}
		assert.Equal(self.T(), lsp.DumpProtool(opened),
			lsp.DumpProtool(validated),
			"Test case %d: %s", idx, tc.Name)
	}
}

// Validate keeps no state: a document is never cached, even when
// many callers validate at once.
func (self *LSPTestSuite) TestValidateIsStateless() {
	lsp_service := lsp.NewLSPServer(self.ConfigObj).(*lsp.LSPServer)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			query := "SELECT * FROM scope()"
			if i%2 == 0 {
				query = "SELECT * FROM scopeXXX()"
			}
			diagnostics, err := lsp_service.Validate(self.Ctx,
				&lsp.ValidateParams{Text: query})
			assert.NoError(self.T(), err)
			if i%2 == 0 {
				assert.Equal(self.T(), 1, len(diagnostics))
			} else {
				assert.Equal(self.T(), 0, len(diagnostics))
			}
		}(i)
	}
	wg.Wait()

	_, err := lsp_service.GetDoc(self.Ctx, "vql://validate")
	assert.Error(self.T(), err)
}

// Through the gRPC dispatcher, a valid query returns an empty JSON
// list rather than null.
func (self *LSPTestSuite) TestValidateOpDispatch() {
	lsp_service := lsp.NewLSPServer(self.ConfigObj).(*lsp.LSPServer)

	for _, tc := range []struct {
		query    string
		expected int
	}{
		{"SELECT * FROM scope()", 0},
		{"SELECT * FROM scopeXXX()", 1},
	} {
		resp, err := lsp_service.LSP(self.Ctx, "test", &api_proto.LSPRequest{
			Operation: client.ValidateOp,
			Json:      json.MustMarshalString(&lsp.ValidateParams{Text: tc.query}),
		})
		assert.NoError(self.T(), err)

		// Empty list, never null.
		if tc.expected == 0 {
			assert.Equal(self.T(), "[]", resp.Json)
		}

		var diagnostics []protocol.Diagnostic
		assert.NoError(self.T(),
			protocol.Unmarshal([]byte(resp.Json), &diagnostics))
		assert.NotNil(self.T(), diagnostics)
		assert.Equal(self.T(), tc.expected, len(diagnostics))
	}
}
