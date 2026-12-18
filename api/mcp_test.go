package api_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	"www.velocidex.com/golang/velociraptor/api"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/crypto"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

const mcpInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
	`{"protocolVersion":"2025-06-18","capabilities":{},` +
	`"clientInfo":{"name":"mcp-test","version":"0"}}}`

const mcpToolsList = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`

type MCPServiceTest struct {
	test_utils.TestSuite

	url     string
	ca_pool *x509.CertPool
	server  string
	cancel  func()
	wg      *sync.WaitGroup
}

func (self *MCPServiceTest) SetupTest() {
	self.TestSuite.SetupTest()

	// A free port for the service.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(self.T(), err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(self.T(), l.Close())

	self.ConfigObj.MCP = &config_proto.MCPConfig{
		BindAddress: "127.0.0.1",
		BindPort:    uint32(port),
	}
	self.url = fmt.Sprintf("https://127.0.0.1:%d/mcp", port)

	self.ca_pool = x509.NewCertPool()
	require.True(self.T(), self.ca_pool.AppendCertsFromPEM(
		[]byte(self.ConfigObj.Client.CaCertificate)))
	// Agents check the certificate against the hostname they connect
	// to: the service's is issued for Frontend.hostname.
	self.server = self.ConfigObj.Frontend.Hostname

	ctx, cancel := context.WithCancel(self.Ctx)
	self.cancel = cancel
	self.wg = &sync.WaitGroup{}
	require.NoError(self.T(), api.StartMCPService(ctx, self.wg, self.ConfigObj))
}

func (self *MCPServiceTest) TearDownTest() {
	self.cancel()
	self.wg.Wait()
	self.TestSuite.TearDownTest()
}

// addUser makes a user as config api_client does: a certificate from
// the server's CA, pinned to the user, and a policy.
func (self *MCPServiceTest) addUser(name string, policy *acl_proto.ApiClientACL) tls.Certificate {
	bundle, err := crypto.GenerateServerCert(self.ConfigObj, name)
	require.NoError(self.T(), err)

	err = services.GetUserManager().SetUser(self.Ctx, &api_proto.VelociraptorUser{
		Name:                   name,
		CertificateFingerprint: bundle.Fingerprint(),
	})
	require.NoError(self.T(), err)
	require.NoError(self.T(), services.SetPolicy(self.ConfigObj, name, policy))

	return self.keyPair(bundle)
}

func (self *MCPServiceTest) keyPair(bundle *crypto.CertBundle) tls.Certificate {
	pair, err := tls.X509KeyPair([]byte(bundle.Cert), []byte(bundle.PrivateKey))
	require.NoError(self.T(), err)
	return pair
}

// post sends one MCP message with cert (none if nil) and returns the
// status, the session ID and the body.
func (self *MCPServiceTest) post(cert *tls.Certificate, session, body string,
	headers ...string) (int, string, string, error) {
	return self.postTo(self.url, cert, session, body, headers...)
}

func (self *MCPServiceTest) postTo(url string, cert *tls.Certificate, session, body string,
	headers ...string) (int, string, string, error) {
	tls_config := &tls.Config{RootCAs: self.ca_pool, ServerName: self.server}
	if cert != nil {
		tls_config.Certificates = []tls.Certificate{*cert}
	}
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: tls_config},
	}
	req, err := http.NewRequest("POST", url, bytes.NewBufferString(body))
	require.NoError(self.T(), err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Mcp-Session-Id"), string(data), nil
}

func (self *MCPServiceTest) TestUsersAndPermissions() {
	t := self.T()
	alice := self.addUser("alice", &acl_proto.ApiClientACL{Roles: []string{"reader"}, Mcp: true})
	bob := self.addUser("bob", &acl_proto.ApiClientACL{Roles: []string{"reader"}, Mcp: true})
	carol := self.addUser("carol", &acl_proto.ApiClientACL{Roles: []string{"administrator"}})

	// No certificate: the handshake fails.
	_, _, _, err := self.post(nil, "", mcpInitialize)
	assert.Error(t, err)

	// A certificate from another CA: the handshake fails too.
	other_ca, err := crypto.GenerateCACert(2048)
	require.NoError(t, err)
	other := proto_clone(self.ConfigObj)
	other.Client.CaCertificate = other_ca.Cert
	other.CA.PrivateKey = other_ca.PrivateKey
	stranger, err := crypto.GenerateServerCert(other, "alice")
	require.NoError(t, err)
	stranger_pair := self.keyPair(stranger)
	_, _, _, err = self.post(&stranger_pair, "", mcpInitialize)
	assert.Error(t, err)

	// A second certificate for alice from the right CA, but not the
	// one pinned to her.
	unpinned, err := crypto.GenerateServerCert(self.ConfigObj, "alice")
	require.NoError(t, err)
	unpinned_pair := self.keyPair(unpinned)
	status, _, body, err := self.post(&unpinned_pair, "", mcpInitialize)
	require.NoError(t, err)
	self.refused(status, body, "not the one issued to its user")

	// The server's own identities are refused, though they are not
	// pinned.
	for _, name := range []string{utils.GetSuperuserName(self.ConfigObj),
		utils.GetGatewayName(self.ConfigObj)} {
		bundle, err := crypto.GenerateServerCert(self.ConfigObj, name)
		require.NoError(t, err)
		pair := self.keyPair(bundle)
		status, _, body, err := self.post(&pair, "", mcpInitialize)
		require.NoError(t, err)
		self.refused(status, body, "one of the server's own identities")
	}

	// A user nobody made, with a certificate from the right CA.
	ghost_bundle, err := crypto.GenerateServerCert(self.ConfigObj, "ghost")
	require.NoError(t, err)
	ghost := self.keyPair(ghost_bundle)
	status, _, body, err = self.post(&ghost, "", mcpInitialize)
	require.NoError(t, err)
	self.refused(status, body, "")

	// A user with no pinned certificate, such as one made in the GUI,
	// on a certificate from the right CA with that name: every client
	// config carries one of those, so it is refused...
	gina_bundle, err := crypto.GenerateServerCert(self.ConfigObj, "gina")
	require.NoError(t, err)
	require.NoError(t, services.GetUserManager().SetUser(self.Ctx,
		&api_proto.VelociraptorUser{Name: "gina"}))
	require.NoError(t, services.SetPolicy(self.ConfigObj, "gina",
		&acl_proto.ApiClientACL{Roles: []string{"reader"}, Mcp: true}))
	gina := self.keyPair(gina_bundle)
	status, _, body, err = self.post(&gina, "", mcpInitialize)
	require.NoError(t, err)
	self.refused(status, body, "not the one issued to its user")

	// A fingerprint of the wrong length, which VerifyFingerprint
	// doesn't compare, is no pin either.
	require.NoError(t, services.GetUserManager().SetUser(self.Ctx,
		&api_proto.VelociraptorUser{Name: "gina", CertificateFingerprint: []byte("short")}))
	status, _, body, err = self.post(&gina, "", mcpInitialize)
	require.NoError(t, err)
	self.refused(status, body, "not the one issued to its user")

	// An administrator without the MCP permission.
	status, _, body, err = self.post(&carol, "", mcpInitialize)
	require.NoError(t, err)
	self.refused(status, body, "user carol does not have the MCP permission")

	// alice with the MCP permission gets a session.
	status, session, body, err := self.post(&alice, "", mcpInitialize)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, body)
	require.NotEmpty(t, session)
	status, _, _, err = self.post(&alice, session,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, status)

	status, _, body, err = self.post(&alice, session, mcpToolsList)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "find_clients")

	// bob can't use alice's session.
	status, _, body, err = self.post(&bob, session, mcpToolsList)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, status, body)

	// Requests from web pages are refused.
	status, _, _, err = self.post(&alice, session, mcpToolsList,
		"Origin", "https://evil.example.com")
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, status)

	// Taking the permission away takes effect on the next request,
	// in a session already open.
	require.NoError(t, services.SetPolicy(self.ConfigObj, "alice",
		&acl_proto.ApiClientACL{Roles: []string{"reader"}}))
	status, _, body, err = self.post(&alice, session, mcpToolsList)
	require.NoError(t, err)
	self.refused(status, body, "user alice does not have the MCP permission")

	// Locking a user cuts off a session already open, as the GUI
	// turns locked users away.
	status, session, body, err = self.post(&bob, "", mcpInitialize)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, body)
	user_manager := services.GetUserManager()
	record, err := user_manager.GetUser(self.Ctx,
		utils.GetSuperuserName(self.ConfigObj), "bob")
	require.NoError(t, err)
	record.Locked = true
	require.NoError(t, user_manager.SetUser(self.Ctx, record))
	status, _, body, err = self.post(&bob, session, mcpToolsList)
	require.NoError(t, err)
	self.refused(status, body, "user bob is locked")
	status, _, body, err = self.post(&bob, "", mcpInitialize)
	require.NoError(t, err)
	self.refused(status, body, "user bob is locked")

	// A notification has no id to answer, so it gets the HTTP status.
	status, _, body, err = self.post(&alice, session,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, status, body)
}

// refused checks a refusal of an MCP request: a JSON-RPC error with
// the reason, which AI clients show, where an HTTP 401 or 403 would
// send them to sign in with OAuth.
func (self *MCPServiceTest) refused(status int, body, reason string) {
	t := self.T()
	assert.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"error":{"code":-32001,"message":"`, body)
	// The id of the request, echoed.
	assert.Regexp(t, `"id":[12],`, body)
	assert.Contains(t, body, reason)
}

// /mcp/<org id> serves another org: the MCP permission is checked
// there, and sessions don't cross orgs.
func (self *MCPServiceTest) TestOrgs() {
	t := self.T()
	org_manager, err := services.GetOrgManager()
	require.NoError(t, err)
	_, err = org_manager.CreateNewOrg("SideOrg", "OSIDE", services.RandomNonce)
	require.NoError(t, err)
	side_config, err := org_manager.GetOrgConfig("OSIDE")
	require.NoError(t, err)
	side_url := self.url + "/OSIDE"

	// erin has MCP in the root org only; frank in both.
	erin := self.addUser("erin", &acl_proto.ApiClientACL{Roles: []string{"reader"}, Mcp: true})
	frank := self.addUser("frank", &acl_proto.ApiClientACL{Roles: []string{"reader"}, Mcp: true})
	require.NoError(t, services.SetPolicy(side_config, "frank",
		&acl_proto.ApiClientACL{Roles: []string{"reader"}, Mcp: true}))

	status, _, body, err := self.postTo(side_url, &erin, "", mcpInitialize)
	require.NoError(t, err)
	self.refused(status, body, "user erin does not have the MCP permission in org OSIDE")

	// An org that doesn't exist is refused like one the user isn't in.
	status, _, body, err = self.postTo(self.url+"/ONOPE", &frank, "", mcpInitialize)
	require.NoError(t, err)
	self.refused(status, body, "user frank does not have the MCP permission in org ONOPE")

	// frank's session in OSIDE works there, not in the root org.
	status, session, body, err := self.postTo(side_url, &frank, "", mcpInitialize)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, body)
	_, _, _, err = self.postTo(side_url, &frank, session,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	require.NoError(t, err)
	status, _, body, err = self.postTo(side_url, &frank, session, mcpToolsList)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "find_clients")

	status, _, body, err = self.post(&frank, session, mcpToolsList)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, status, body)

	// Paths that name no org are not served.
	status, _, _, err = self.postTo(self.url+"/OSIDE/x", &frank, "", mcpInitialize)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, status)
}

func (self *MCPServiceTest) TestPortClash() {
	config_obj := proto_clone(self.ConfigObj)
	config_obj.MCP.BindPort = config_obj.Frontend.BindPort
	err := api.StartMCPService(self.Ctx, &sync.WaitGroup{}, config_obj)
	assert.ErrorContains(self.T(), err, "also Frontend.bind_port")
}

// With pinning off the service can't tell certificates apart, so it
// doesn't start.
func (self *MCPServiceTest) TestNeedsPinning() {
	config_obj := proto_clone(self.ConfigObj)
	config_obj.Security = &config_proto.Security{DisableApiCertificatePinning: true}
	err := api.StartMCPService(self.Ctx, &sync.WaitGroup{}, config_obj)
	assert.ErrorContains(self.T(), err, "needs API certificate pinning")
}

// A minion has no gRPC API to call, so it leaves the MCP service to
// the master: here it would otherwise find the master's port taken.
func (self *MCPServiceTest) TestMinionLeavesItToTheMaster() {
	config_obj := proto_clone(self.ConfigObj)
	config_obj.Frontend.IsMinion = true
	assert.NoError(self.T(), api.StartMCPService(self.Ctx, &sync.WaitGroup{}, config_obj))
}

func proto_clone(config_obj *config_proto.Config) *config_proto.Config {
	return proto.Clone(config_obj).(*config_proto.Config)
}

func TestMCPService(t *testing.T) {
	suite.Run(t, &MCPServiceTest{})
}
