package lsp

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"

	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/lsp/client"
	"www.velocidex.com/golang/velociraptor/utils"
)

type LSPServer struct {
	config_obj *config_proto.Config

	// TODO Replace with LRU
	mu sync.Mutex

	// documents maps an authenticated principal to the documents
	// that principal has open. The same LSPServer is shared by every
	// API user in the org, so the principal must be part of the key:
	// otherwise any reader can list, read and overwrite the open
	// buffers of other users (see GHSA-w86g-2xjh-7rvv). Documents are
	// never shared between principals.
	documents map[string]map[uri.URI]*Document
}

// principalKey is the context key carrying the authenticated
// principal from the API layer into the LSP handlers.
type principalKey struct{}

// WithPrincipal returns a context carrying the authenticated
// principal for an LSP request. The API handler must call this with
// the user it resolved so that document operations are scoped to
// that user.
func WithPrincipal(ctx context.Context, principal string) context.Context {
	return context.WithValue(ctx, principalKey{}, principal)
}

// PrincipalFromContext returns the authenticated principal stored in
// the context, or the empty string if none was set. Direct handler
// calls in tests without a principal share the empty principal's
// store.
func PrincipalFromContext(ctx context.Context) string {
	principal, _ := ctx.Value(principalKey{}).(string)
	return principal
}

func (self *LSPServer) GetDoc(ctx context.Context, id uri.URI) (*Document, error) {
	principal := PrincipalFromContext(ctx)

	self.mu.Lock()
	defer self.mu.Unlock()

	docs, pres := self.documents[principal]
	if !pres {
		return nil, utils.NotFoundError
	}

	doc, pres := docs[id]
	if !pres {
		return nil, utils.NotFoundError
	}
	return doc, nil
}

func (self *LSPServer) setDoc(ctx context.Context, id uri.URI, doc *Document) {
	principal := PrincipalFromContext(ctx)

	self.mu.Lock()
	defer self.mu.Unlock()

	docs, pres := self.documents[principal]
	if !pres {
		docs = make(map[uri.URI]*Document)
		self.documents[principal] = docs
	}
	docs[id] = doc
}

func (self *LSPServer) deleteDoc(ctx context.Context, id uri.URI) {
	principal := PrincipalFromContext(ctx)

	self.mu.Lock()
	defer self.mu.Unlock()

	docs, pres := self.documents[principal]
	if !pres {
		return
	}
	delete(docs, id)

	// Keep the outer map tidy so a closed session does not leave an
	// empty entry behind.
	if len(docs) == 0 {
		delete(self.documents, principal)
	}
}

func (self *LSPServer) returnRespose(resp any) (*api_proto.LSPResponse, error) {
	serialized, err := protocol.Marshal(resp)
	if err != nil {
		return nil, err
	}

	return &api_proto.LSPResponse{
		Json: string(serialized),
	}, nil
}

// Main dispatch for the lsp server.
func (self *LSPServer) LSP(
	ctx context.Context,
	principal string,
	in *api_proto.LSPRequest) (resp *api_proto.LSPResponse, err error) {

	// Scope every document operation in this call to the
	// authenticated principal. The API handler passes the user it
	// resolved; handlers read it back through PrincipalFromContext.
	ctx = WithPrincipal(ctx, principal)

	// A panic in any feature handler must never take down the
	// frontend - recover it and report the failure to the client as
	// a regular error.
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		logger := logging.GetLogger(self.config_obj,
			&logging.FrontendComponent)
		logger.Error("LSP %v: recovered from panic: %v\n%v",
			in.Operation, r, string(debug.Stack()))
		err = fmt.Errorf("LSP operation %v failed: %v", in.Operation, r)
	}()

	switch in.Operation {
	case client.InitializeOp:
		req := &protocol.InitializeParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.Initialize(ctx, req)
		if err != nil {
			return nil, err
		}

		return self.returnRespose(result)

	case client.DidOpenOp:
		req := &protocol.DidOpenTextDocumentParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.DidOpen(ctx, req)
		if err != nil {
			return nil, err
		}

		return self.returnRespose(result)

	case client.DidChangeOp:
		req := &protocol.DidChangeTextDocumentParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.DidChange(ctx, req)
		if err != nil {
			return nil, err
		}

		return self.returnRespose(result)

	case client.DidCloseOp:
		req := &protocol.DidCloseTextDocumentParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.DidClose(ctx, req)
		if err != nil {
			return nil, err
		}

		return self.returnRespose(result)

	case client.CompletionOp:
		req := &protocol.CompletionParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.Completion(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.HoverOp:
		req := &protocol.HoverParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.Hover(ctx, req)
		if err != nil {
			return nil, err
		}

		// A typed nil pointer would be marshalled as
		// {"contents":null} which crashes editor clients - marshal
		// an untyped null result instead.
		if result == nil {
			return self.returnRespose(nil)
		}
		return self.returnRespose(result)

	case client.FormattingOp:
		req := &protocol.DocumentFormattingParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.Formatting(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.SignatureHelpOp:
		req := &protocol.SignatureHelpParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.SignatureHelp(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.FoldingRangesOp:
		req := &protocol.FoldingRangeParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.FoldingRanges(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.WorkspaceSymbolsOp:
		req := &protocol.WorkspaceSymbolParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.Symbols(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.DocumentSymbolsOp:
		req := &protocol.DocumentSymbolParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.DocumentSymbol(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.InlayHintOp:
		req := &protocol.InlayHintParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.InlayHint(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.CodeActionOp:
		req := &protocol.CodeActionParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.CodeAction(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.ReferencesOp:
		req := &protocol.ReferenceParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.References(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.PrepareRenameOp:
		req := &protocol.PrepareRenameParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.PrepareRename(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.RenameOp:
		req := &protocol.RenameParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.Rename(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.SemanticTokensOp:
		req := &protocol.SemanticTokensParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.SemanticTokensFull(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.DiagnosticOp:
		req := &protocol.DocumentDiagnosticParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.Diagnostic(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.SymbolOp:
		req := &protocol.DocumentSymbolParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.DocumentSymbol(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.DocumentHighlightOp:
		req := &protocol.DocumentHighlightParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.DocumentHighlight(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	case client.ValidateOp:
		req := &ValidateParams{}
		err := protocol.Unmarshal([]byte(in.Json), req)
		if err != nil {
			return nil, err
		}

		result, err := self.Validate(ctx, req)
		if err != nil {
			return nil, err
		}
		return self.returnRespose(result)

	}
	return nil, utils.NotImplementedError
}

func NewLSPServer(config_obj *config_proto.Config) services.LSPServer {
	return &LSPServer{
		config_obj: config_obj,
		documents:  make(map[string]map[uri.URI]*Document),
	}
}
