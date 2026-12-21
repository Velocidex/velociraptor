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
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/grpc_client"
	logging "www.velocidex.com/golang/velociraptor/logging"
	mcp_proxy "www.velocidex.com/golang/velociraptor/services/mcp"
)

// listenDeprecated is printed and logged when --listen is used.
const listenDeprecated = "--listen is deprecated and will be removed in a " +
	"later release: serve MCP from the Velociraptor server instead, with " +
	"the MCP section of the server config"

var (
	mcp_cmd = app.Command("mcp",
		"Run an MCP server on stdin/stdout, or over HTTP with --listen, for "+
			"an existing Velociraptor server. Needs an API client config "+
			"(--api_config); every tool call is made as that API user.")

	mcp_enable = mcp_cmd.Flag("enable",
		"Comma separated tool tiers to enable besides read: collect, hunt, query, server").
		Default("").String()

	mcp_log_file = mcp_cmd.Flag("log",
		"Write one line per tool call to this file (stdout carries the protocol)").
		String()

	mcp_page_rows = mcp_cmd.Flag("page_rows",
		"Most rows get_results returns per page").Default("200").Uint64()

	mcp_reply_bytes = mcp_cmd.Flag("reply_bytes",
		"Most bytes in one tool reply").Default("24576").Int()

	mcp_collect_max_rows = mcp_cmd.Flag("collect_max_rows",
		"Row limit for collections a model starts").Default("10000").Uint64()

	mcp_collect_max_upload = mcp_cmd.Flag("collect_max_upload",
		"Upload byte limit for collections a model starts").
		Default("104857600").Uint64()

	mcp_collect_timeout = mcp_cmd.Flag("collect_timeout",
		"Timeout in seconds for collections a model starts").
		Default("600").Uint64()

	mcp_call_timeout = mcp_cmd.Flag("call_timeout",
		"Seconds before a tool call that gets no answer from the server fails").
		Default("60").Int()

	mcp_force_without_confirmation = mcp_cmd.Flag("force_without_confirmation",
		"Let collect_artifact run an artifact meant for another OS (force) "+
			"without asking the user to confirm. Only for unattended agents.").Bool()

	mcp_start_hunt_without_confirmation = mcp_cmd.Flag("start_hunt_without_confirmation",
		"Let start_hunt run without asking the user to confirm. "+
			"Only for unattended agents.").Bool()

	mcp_allow_query_with_collect = mcp_cmd.Flag("allow_query_with_collect",
		"Allow --enable query together with collect, hunt or server, or with an API "+
			"user that has more than the api role. run_vql can then collect and start "+
			"hunts in VQL without those tools' confirmations and limits.").Bool()

	mcp_listen = mcp_cmd.Flag("listen",
		"Deprecated: serve MCP from the Velociraptor server instead (the "+
			"MCP section of the server config). Serve MCP over HTTP on this "+
			"host:port instead of stdin/stdout. "+
			"Needs --token_file, and --tls_cert and --tls_key unless the "+
			"address is a loopback address").String()

	mcp_token_file = mcp_cmd.Flag("token_file",
		"With --listen: a file holding the bearer token callers must send "+
			"(make one with: (umask 077; openssl rand -hex 32 > FILE)). "+
			"On Linux and macOS only its owner may read it.").
		String()

	mcp_tls_cert = mcp_cmd.Flag("tls_cert",
		"With --listen: TLS certificate file (PEM)").String()

	mcp_tls_key = mcp_cmd.Flag("tls_key",
		"With --listen: TLS private key file (PEM)").String()

	mcp_allowed_origins = mcp_cmd.Flag("allowed_origins",
		"With --listen: comma separated web origins (https://app.example.com) "+
			"whose requests are accepted, for an MCP client that runs in a "+
			"browser or webview; they still need the token. Requests with "+
			"any other Origin get 403.").String()

	mcp_session_timeout = mcp_cmd.Flag("session_timeout",
		"With --listen: seconds before an idle session is closed").
		Default("3600").Int()

	mcp_collect_cpu = mcp_cmd.Flag("collect_cpu_limit",
		"CPU limit in percent for collections a model starts").
		Default("50").Float64()
)

func init() {
	command_handlers = append(command_handlers, func(command string) bool {
		switch command {
		case mcp_cmd.FullCommand():
			FatalIfError(mcp_cmd, doMCP)
		default:
			return false
		}
		return true
	})
}

func doMCP() error {
	// stdout is the protocol channel: nothing else may write to it.
	logging.DisableLogging()

	config_obj, err := APIConfigLoader.WithNullLoader().
		LoadAndValidate()
	if err != nil {
		return err
	}

	// Unlike the LSP server, which falls back to the superuser when
	// given a server config, this refuses to start without a named
	// API user: everything a model does must be attributable to, and
	// limited by, an API user's permissions.
	if config_obj.ApiConfig == nil || config_obj.ApiConfig.Name == "" {
		return fmt.Errorf("mcp needs an API client config (--api_config) " +
			"so every call is made as a named API user")
	}

	// Check the HTTP flags before connecting to anything.
	var http_opts *mcp_proxy.HTTPOptions
	if *mcp_listen != "" {
		if *mcp_token_file == "" {
			return fmt.Errorf("--listen needs --token_file: every caller " +
				"must present a bearer token")
		}
		if (*mcp_tls_cert == "") != (*mcp_tls_key == "") {
			return fmt.Errorf("--tls_cert and --tls_key go together")
		}
		token, err := mcp_proxy.ReadTokenFile(*mcp_token_file)
		if err != nil {
			return err
		}
		origins, err := mcp_proxy.ParseAllowedOrigins(*mcp_allowed_origins)
		if err != nil {
			return err
		}
		http_opts = &mcp_proxy.HTTPOptions{
			Addr:           *mcp_listen,
			CertFile:       *mcp_tls_cert,
			KeyFile:        *mcp_tls_key,
			Token:          token,
			SessionTimeout: time.Duration(*mcp_session_timeout) * time.Second,
			AllowedOrigins: origins,
		}
	} else if *mcp_token_file != "" || *mcp_tls_cert != "" ||
		*mcp_tls_key != "" || *mcp_allowed_origins != "" {
		return fmt.Errorf("--token_file, --tls_cert, --tls_key and " +
			"--allowed_origins only " +
			"apply with --listen")
	}

	tiers, err := mcp_proxy.ParseTiers([]string{*mcp_enable})
	if err != nil {
		return err
	}

	tier_warning, err := mcp_proxy.CheckTiers(tiers, *mcp_allow_query_with_collect)
	if err != nil {
		return err
	}
	if tier_warning != "" {
		// stdout carries the protocol; stderr ends up in the AI
		// client's log.
		fmt.Fprintln(os.Stderr, tier_warning)
	}

	var log_out io.Writer = io.Discard
	if *mcp_log_file != "" {
		fd, err := os.OpenFile(*mcp_log_file,
			os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		if err != nil {
			return err
		}
		defer fd.Close()
		log_out = fd
	}
	logger := slog.New(slog.NewJSONHandler(log_out, nil)).With(
		"api_user", config_obj.ApiConfig.Name)

	ctx, cancel := Install_sig_handler()
	defer cancel()

	api_client, closer, err := grpc_client.Factory.GetAPIClient(
		ctx, grpc_client.API_User, config_obj)
	if err != nil {
		return err
	}
	defer func() { _ = closer() }()

	// One velociraptor mcp sees only its own tiers; the server knows
	// what the API user may do. Ask now, so a query tier that runs as
	// a user that can collect fails at start. If the server can't be
	// asked yet, run_vql asks before its first query.
	user_warning := ""
	if tiers[mcp_proxy.TierQuery] {
		check_ctx, check_cancel := context.WithTimeout(ctx, 10*time.Second)
		user_warning, err = mcp_proxy.CheckQueryUser(check_ctx,
			mcp_proxy.RelayBackend(func() api_proto.APIClient { return api_client }, "", 10),
			*mcp_allow_query_with_collect)
		check_cancel()
		if err != nil {
			return err
		}
		if user_warning != "" {
			fmt.Fprintln(os.Stderr, user_warning)
		}
	}

	server := mcp_proxy.NewMCPProxy(ctx, api_client, grpc_client.API_User,
		config_obj, mcp_proxy.Options{
			Tiers:                        tiers,
			Version:                      constants.VERSION,
			MaxPageRows:                  *mcp_page_rows,
			MaxReplyBytes:                *mcp_reply_bytes,
			CollectMaxRows:               *mcp_collect_max_rows,
			CollectMaxUploadBytes:        *mcp_collect_max_upload,
			CollectTimeout:               *mcp_collect_timeout,
			CollectCPULimit:              float32(*mcp_collect_cpu),
			CallTimeout:                  time.Duration(*mcp_call_timeout) * time.Second,
			ForceWithoutConfirmation:     *mcp_force_without_confirmation,
			StartHuntWithoutConfirmation: *mcp_start_hunt_without_confirmation,
			AllowQueryWithCollect:        *mcp_allow_query_with_collect,
			Logger:                       logger,
		})

	logger.Info("mcp server starting", "tiers", tiers)
	listen_warning := ""
	if http_opts != nil {
		listen_warning = listenDeprecated
		fmt.Fprintln(os.Stderr, listen_warning)
	}
	for _, w := range []string{tier_warning, user_warning, listen_warning} {
		if w != "" {
			logger.Warn(w, "allow_query_with_collect", *mcp_allow_query_with_collect)
		}
	}
	if http_opts != nil {
		http_opts.Logger = logger
		return mcp_proxy.ServeHTTP(ctx, server, *http_opts)
	}

	// The MCP protocol runs over stdio. It is important that nothing
	// else writes to stdout.
	return server.Run(ctx, &sdk.StdioTransport{})
}
