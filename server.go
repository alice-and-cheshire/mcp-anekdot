package main

// server.go builds the MCP server from the configuration: one tool, anekdot.

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/alice-and-cheshire/mcp-anekdot/internal/anekdot"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// config is what the server reads from the environment (README.md lists the variables).
type config struct {
	// SiteURL is the root of the site (ANEKDOT_URL); empty means https://www.anekdot.ru.
	SiteURL string
	// HTTP is the client for the site.
	HTTP *http.Client
}

func configFrom(getenv func(string) string) (config, error) {
	ipv4, err := envBool(getenv, "IPV4_ONLY", false)
	if err != nil {
		return config{}, err
	}
	return config{SiteURL: strings.TrimRight(strings.TrimSpace(getenv("ANEKDOT_URL")), "/"), HTTP: httpClient(ipv4)}, nil
}

// newServer builds the MCP server with the anekdot tool. The joke stock lives as long as the
// process: "another joke" in a later call does not repeat one.
func newServer(c config, log *slog.Logger) *mcp.Server {
	a := &anekdot.Service{HTTP: c.HTTP, Log: log, URL: c.SiteURL}
	s := mcp.NewServer(&mcp.Implementation{Name: name, Title: "Anekdots", Version: version}, nil)
	addTool(s, anekdot.ToolName, anekdot.Description, true, func(ctx context.Context, args anekdot.Args) (anekdot.Result, error) {
		return a.Run(ctx, args), nil
	})
	return s
}

// addTool registers a typed tool; the SDK derives the input and output schemas from A and R.
// readOnly is a hint to clients that the tool changes nothing.
func addTool[A, R any](s *mcp.Server, name, description string, readOnly bool, run func(context.Context, A) (R, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly}},
		func(ctx context.Context, _ *mcp.CallToolRequest, args A) (*mcp.CallToolResult, R, error) {
			r, err := run(ctx, args)
			return nil, r, err
		})
}
