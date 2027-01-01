/*
Velociraptor - Dig Deeper
Copyright (C) 2019-2025 Rapid7 Inc.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published
by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/

package api

// The MCP service: MCP for AI agents, served by the frontend on a
// port of its own over mutual TLS. A caller presents a client
// certificate issued by the Velociraptor CA (config api_client),
// which names a Velociraptor user and is pinned to that user, as on
// the gRPC API. That user needs the MCP permission. Tool calls then
// run as VQL in this process as that user, checked by the same ACLs
// as a notebook, so the user's own permissions apply to everything an
// agent does.

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Velocidex/ordereddict"
	"google.golang.org/protobuf/reflect/protoreflect"
	"www.velocidex.com/golang/velociraptor/acls"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	mcp_service "www.velocidex.com/golang/velociraptor/services/mcp"
	"www.velocidex.com/golang/velociraptor/utils"
)

// StartMCPService starts the MCP service if the config asks for it
// (MCP.bind_port).
func StartMCPService(
	ctx context.Context,
	wg *sync.WaitGroup,
	config_obj *config_proto.Config) error {

	cfg := config_obj.MCP
	if cfg == nil || cfg.BindPort == 0 {
		return nil
	}

	logger := logging.GetLogger(config_obj, &logging.FrontendComponent)

	// Tool calls go to the gRPC API, which runs on the master only.
	if !services.IsMaster(config_obj) {
		logger.Info("MCP service: runs on the master frontend only")
		return nil
	}

	err := checkMCPPort(config_obj)
	if err != nil {
		return err
	}

	// Pinning lets in only the certificate last issued to the user, so
	// issuing a new one cuts off a lost one.
	if pinningDisabled(config_obj) {
		return errors.New("MCP service: needs API certificate pinning, " +
			"but Security.disable_api_certificate_pinning is set")
	}

	opts, warning, err := mcp_service.OptionsFromConfig(cfg, constants.VERSION)
	if err != nil {
		return err
	}
	if warning != "" {
		logger.Warn("MCP service: %v", warning)
	}

	ca_pool, err := mcpCAPool(config_obj)
	if err != nil {
		return err
	}

	tls_config := &tls.Config{}
	err = getTLSConfig(config_obj, tls_config)
	if err != nil {
		return err
	}
	tls_config.Certificates, err = mcpCertificates(config_obj)
	if err != nil {
		// An expired certificate must not stop the whole server.
		logger.Error("MCP service: not started: %v", err)
		return nil
	}
	err = addClientCerts(config_obj, tls_config)
	if err != nil {
		return err
	}

	session_timeout := time.Hour
	if cfg.SessionTimeout > 0 {
		session_timeout = time.Duration(cfg.SessionTimeout) * time.Second
	}

	// No HTTP proxy can sit in front of mutual TLS, so a forwarded
	// address could only come from the caller: leave out
	// GUI.forwarded_proxy_header.
	filter_config := &config_proto.Config{GUI: &config_proto.GUIConfig{
		AllowedCidr: config_obj.GUI.GetAllowedCidr(),
	}}
	handler := ipFilter(filter_config, mcp_service.NewFrontendHandler(
		mcp_service.FrontendOptions{
			Server:   opts,
			Identify: mcpIdentify(config_obj, ca_pool),
			// Each user's VQL runs in this process, as that user,
			// checked by the same ACLs as a notebook.
			Backend:        mcp_service.LocalBackend,
			OrgsWithoutMCP: mcpOrgsWithout,
			SessionTimeout: session_timeout,
			Logger: slog.New(slog.NewTextHandler(
				&mcpLogWriter{logger: logger}, nil)).With("service", "mcp"),
		}))

	bind_addr := net.JoinHostPort(cfg.BindAddress, fmt.Sprintf("%d", cfg.BindPort))
	listener, err := tls.Listen("tcp", bind_addr, tls_config)
	if err != nil {
		return fmt.Errorf("MCP service: %w", err)
	}

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No WriteTimeout: replies stream for as long as a tool call
		// runs.
		ErrorLog: utils.NewStandardLogger(
			logging.NewPlainLogger(config_obj, &logging.FrontendComponent)),
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		err := server.Serve(listener)
		if err != nil && err != http.ErrServerClosed {
			logger.Error("MCP service: %v", err)
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			warning := mcpExpiryWarning(tls_config.Certificates[0].Leaf)
			if warning != "" {
				logger.Warn("MCP service: %v", warning)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(24 * time.Hour):
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-ctx.Done()

		logger.Info("<red>Shutting down</> MCP service")
		timeout_ctx, cancel := utils.WithTimeoutCause(
			context.Background(), 10*time.Second,
			errors.New("MCP service deadline reached"))
		defer cancel()

		// Open event streams don't end by themselves.
		if err := server.Shutdown(timeout_ctx); err != nil {
			_ = server.Close()
		}
	}()

	// No angle brackets: the logger takes them for color markup.
	logger.Info("Launched MCP service on https://%v%v for the root org, "+
		"and %v/ORG_ID for each other org", bind_addr, mcp_service.HTTPPath,
		mcp_service.HTTPPath)
	return nil
}

// checkMCPPort refuses a port another listener of this server uses.
// The frontend in particular can't share it: clients have no
// certificate to present, and TLS asks for one before any HTTP.
func checkMCPPort(config_obj *config_proto.Config) error {
	port := config_obj.MCP.BindPort
	taken := map[string]uint32{}
	if config_obj.Frontend != nil {
		taken["Frontend"] = config_obj.Frontend.BindPort
	}
	if config_obj.GUI != nil {
		taken["GUI"] = config_obj.GUI.BindPort
	}
	if config_obj.API != nil {
		taken["API"] = config_obj.API.BindPort
	}
	if config_obj.Monitoring != nil {
		taken["Monitoring"] = config_obj.Monitoring.BindPort
	}
	for name, other := range taken {
		if other == port {
			return fmt.Errorf("MCP.bind_port %d is also %s.bind_port: "+
				"the MCP service needs a port of its own", port, name)
		}
	}
	return nil
}

// mcpCertificates is the certificate the MCP service presents: the
// operator's own (Frontend.tls_certificate_filename) or the one in the
// MCP section. AI clients check it against the hostname they connect
// to, unlike Velociraptor clients, which pin the frontend
// certificate's fixed name, so that one won't do.
func mcpCertificates(config_obj *config_proto.Config) ([]tls.Certificate, error) {
	if config_obj.Frontend == nil {
		return nil, errors.New("no Frontend section in the config")
	}
	if config_obj.Frontend.TlsCertificateFilename != "" {
		return getCertificates(config_obj)
	}

	const fix = "run `velociraptor config reissue_certs` and use the " +
		"config it prints, or set Frontend.tls_certificate_filename"
	if config_obj.MCP.Certificate == "" || config_obj.MCP.PrivateKey == "" {
		return nil, errors.New("no MCP.certificate and MCP.private_key " +
			"in the config: " + fix)
	}
	cert, err := tls.X509KeyPair(
		[]byte(config_obj.MCP.Certificate), []byte(config_obj.MCP.PrivateKey))
	if err != nil {
		return nil, fmt.Errorf("MCP.certificate: %w", err)
	}
	now := utils.GetTime().Now()
	if now.Before(cert.Leaf.NotBefore) || now.After(cert.Leaf.NotAfter) {
		return nil, fmt.Errorf("MCP.certificate is valid from %v to %v: %v",
			cert.Leaf.NotBefore.Format(time.RFC3339),
			cert.Leaf.NotAfter.Format(time.RFC3339), fix)
	}
	err = cert.Leaf.VerifyHostname(config_obj.Frontend.Hostname)
	if err != nil {
		return nil, fmt.Errorf("MCP.certificate is not for "+
			"Frontend.hostname (%w): %v", err, fix)
	}
	return []tls.Certificate{cert}, nil
}

// mcpExpiryWarning says so if cert has expired or will within 30 days.
func mcpExpiryWarning(cert *x509.Certificate) string {
	now := utils.GetTime().Now()
	expires := cert.NotAfter.Format(time.RFC3339)
	if now.After(cert.NotAfter) {
		return "the certificate expired at " + expires +
			", so agents can't connect: replace it and restart the server"
	}
	if now.Add(30 * 24 * time.Hour).After(cert.NotAfter) {
		return "the certificate expires at " + expires +
			": replace it and restart the server before then"
	}
	return ""
}

// mcpCAPool is the Velociraptor CA alone: a caller's certificate must
// be issued by it directly, as on the gRPC API.
func mcpCAPool(config_obj *config_proto.Config) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if config_obj.Client == nil ||
		!pool.AppendCertsFromPEM([]byte(config_obj.Client.CaCertificate)) {
		return nil, errors.New("MCP service: no CA certificate in Client.ca_certificate")
	}
	return pool, nil
}

// mcpOrgsWithout names the orgs where user has a permission but not
// mcp. The query tier can act in all of them from run_vql, so it needs
// mcp in each. An org that can't be checked, or is redirected to
// another server, fails the check.
func mcpOrgsWithout(user string) mcp_service.OrgsWithoutMCP {
	return func(ctx context.Context) ([]string, error) {
		org_manager, err := services.GetOrgManager()
		if err != nil {
			return nil, err
		}
		missing := []string{}
		for _, org := range org_manager.ListOrgs() {
			// run_vql can reach a redirected org, but the user's
			// permissions there are on the other server.
			if org.Redirected {
				return nil, fmt.Errorf("org %v (%v) is served by another "+
					"server, where this one can't check the MCP permission. "+
					"The query tier can't run on a server with redirected orgs",
					org.Name, org.Id)
			}
			org_config, err := org_manager.GetOrgConfig(org.Id)
			if err != nil {
				return nil, fmt.Errorf("org %v (%v): %w", org.Name, org.Id, err)
			}
			policy, err := services.GetEffectivePolicy(org_config, user)
			if errors.Is(err, utils.NotFoundError) {
				// Not a user of this org.
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("org %v (%v): %w", org.Name, org.Id, err)
			}
			if !anyPermission(policy) {
				continue
			}
			ok, err := services.CheckAccess(org_config, user, acls.MCP)
			if err != nil {
				return nil, fmt.Errorf("org %v (%v): %w", org.Name, org.Id, err)
			}
			if !ok {
				missing = append(missing, fmt.Sprintf("%v (%v)",
					org.Name, utils.NormalizedOrgId(org.Id)))
			}
		}
		return missing, nil
	}
}

// anyPermission is true if the policy grants any permission.
func anyPermission(policy *acl_proto.ApiClientACL) bool {
	found := false
	policy.ProtoReflect().Range(func(
		field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() == protoreflect.BoolKind && value.Bool() {
			found = true
			return false
		}
		return true
	})
	return found
}

// mcpIdentify finds the user a request's client certificate is pinned
// to and checks that the user has the MCP permission in org.
func mcpIdentify(config_obj *config_proto.Config,
	ca_pool *x509.CertPool) mcp_service.Identify {
	limit := &auditLimit{now: time.Now}
	return func(r *http.Request, org string) (string, int, error) {
		user, err := mcpCertUser(r, config_obj, ca_pool)
		if err != nil {
			limit.audit(r, config_obj, "", "MCP: client certificate refused", err)
			return "", http.StatusUnauthorized, err
		}

		// An org that doesn't exist and one the user isn't in are
		// refused alike, so the reply doesn't say which orgs exist.
		org_config := config_obj
		if !utils.IsRootOrg(org) {
			org_manager, err := services.GetOrgManager()
			if err == nil {
				org_config, err = org_manager.GetOrgConfig(org)
			}
			if err != nil {
				org_config = nil
			}
		}
		ok := false
		if org_config != nil {
			ok, err = services.CheckAccess(org_config, user, acls.MCP)
		}
		if err != nil || !ok {
			refusal := fmt.Errorf(
				"user %v does not have the MCP permission in org %v", user, org)
			limit.audit(r, config_obj, user, "MCP: user lacks the MCP permission", refusal)
			return "", http.StatusForbidden, refusal
		}
		return user, 0, nil
	}
}

// mcpCertUser verifies the leaf certificate against the Velociraptor
// CA, with no intermediates, and finds the user it is pinned to, as
// services/users.GetGRPCUserInfo does for the gRPC API.
func mcpCertUser(r *http.Request, config_obj *config_proto.Config,
	ca_pool *x509.CertPool) (string, error) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return "", errors.New("a client certificate is required")
	}

	// Only the leaf proves the caller holds its key.
	cert := r.TLS.PeerCertificates[0]
	chains, err := cert.Verify(x509.VerifyOptions{
		CurrentTime:   utils.GetTime().Now(),
		Intermediates: nil,
		Roots:         ca_pool,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil || len(chains) == 0 {
		return "", errors.New("the client certificate was not issued by this server's CA")
	}

	name, err := services.VerifyFingerprint(r.Context(), config_obj, cert)
	if err != nil {
		return "", errors.New("the client certificate is not the one issued to its user")
	}

	// VerifyFingerprint lets the server's own identities through
	// unpinned; they have every permission, and agents have no use
	// for them.
	if utils.IsSuperuser(config_obj, name) || utils.IsGatewayUser(config_obj, name) {
		return "", fmt.Errorf("%v is one of the server's own identities, "+
			"not a user", name)
	}

	record, err := services.GetUserManager().GetUserWithHashes(
		r.Context(), utils.GetSuperuserName(config_obj),
		name, services.NoOrgs)
	if err != nil {
		return "", fmt.Errorf("no user %v", name)
	}

	// VerifyFingerprint doesn't check a user with no pinned
	// certificate, such as one made in the GUI. This service needs the
	// pin that config api_client sets.
	if len(record.CertificateFingerprint) != sha256.Size {
		return "", errors.New("the client certificate is not the one issued to its user")
	}

	// The GUI turns locked users away; so does the MCP service.
	if record.Locked {
		return "", fmt.Errorf("user %v is locked", name)
	}
	return name, nil
}

func pinningDisabled(config_obj *config_proto.Config) bool {
	return config_obj.Security != nil &&
		config_obj.Security.DisableApiCertificatePinning
}

// mcpAuditMax is the most refusals written to the audit log in a
// minute. Any client's own certificate passes the TLS handshake, so
// without a limit one endpoint could fill the audit log.
const mcpAuditMax = 10

// auditLimit counts audit records in one-minute windows.
type auditLimit struct {
	mu      sync.Mutex
	now     func() time.Time
	window  time.Time
	written int
	skipped int
}

// allow says whether to write one more record, and how many were
// skipped in the window that just ended, to report once.
func (self *auditLimit) allow() (ok bool, skipped int) {
	self.mu.Lock()
	defer self.mu.Unlock()
	now := self.now()
	if now.Sub(self.window) >= time.Minute {
		skipped = self.skipped
		self.window, self.written, self.skipped = now, 0, 0
	}
	if self.written >= mcpAuditMax {
		self.skipped++
		return false, skipped
	}
	self.written++
	return true, skipped
}

func (self *auditLimit) audit(r *http.Request, config_obj *config_proto.Config,
	user, operation string, reason error) {
	ok, skipped := self.allow()
	if skipped > 0 {
		logger := logging.GetLogger(config_obj, &logging.FrontendComponent)
		logger.Warn("MCP: %v refused requests in the last minute were not audited", skipped)
	}
	if ok {
		mcpAudit(r, config_obj, user, operation, reason)
	}
}

func mcpAudit(r *http.Request, config_obj *config_proto.Config,
	user, operation string, reason error) {
	remote_addr := utils.RemoteAddr(r, config_obj.GUI.GetForwardedProxyHeader())
	err := services.LogAudit(r.Context(), config_obj, user, operation,
		ordereddict.NewDict().
			Set("reason", reason.Error()).
			Set("remote", r.RemoteAddr).
			Set("path", r.URL.Path).
			Set("ip", remote_addr))
	if err != nil {
		logger := logging.GetLogger(config_obj, &logging.FrontendComponent)
		logger.Error("MCP audit: %v %v %v", operation, user, r.RemoteAddr)
	}
}

// mcpLogWriter passes the MCP service's log lines to the frontend log.
type mcpLogWriter struct {
	logger *logging.LogContext
}

func (self *mcpLogWriter) Write(p []byte) (int, error) {
	self.logger.Info("%s", mcpLogText(string(p)))
	return len(p), nil
}

// The logger takes <...> for color markup and drops it, and tool
// arguments come from the model: escape the brackets, as JSON does,
// so the line records exactly what was called.
var mcpLogEscaper = strings.NewReplacer("<", `\u003c`, ">", `\u003e`)

func mcpLogText(line string) string {
	return mcpLogEscaper.Replace(strings.TrimSpace(line))
}
