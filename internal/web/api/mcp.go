package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/docs"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type apiDocument struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type mcpAPIInfo struct {
	MCPURL        string        `json:"mcp_url"`
	APIBaseURL    string        `json:"api_base_url"`
	OpenAPIIndex  string        `json:"openapi_index"`
	Documents     []apiDocument `json:"documents"`
	Authorization string        `json:"authorization"`
}

func mcpInfo(r *http.Request) mcpAPIInfo {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") || strings.EqualFold(r.Header.Get("X-Forwarded-Scheme"), "https") {
		scheme = "https"
	}
	// Keep the observed Host and port; never return arbitrary forwarded hosts,
	// query parameters, userinfo, or the incoming token in a discovery link.
	base := (&url.URL{Scheme: scheme, Host: r.Host}).String()
	info := mcpAPIInfo{MCPURL: base + "/mcp", APIBaseURL: base, OpenAPIIndex: base + "/api-docs", Authorization: "Bearer <OWL_API_TOKEN>"}
	for _, name := range docs.OpenAPIFiles() {
		info.Documents = append(info.Documents, apiDocument{name, base + "/api-docs/" + name})
	}
	return info
}

func requireMCPBearer(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	// Do not accept credentials in the discovery URL, where they can be logged or copied.
	// The existing middleware still verifies the actual Bearer token.
	query := c.Request.URL.Query()
	if query.Has("token") {
		query.Del("token")
		c.Request.URL.RawQuery = query.Encode()
		c.Request.RequestURI = c.Request.URL.RequestURI()
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"msg": "请勿在 URL 中传递 Token"})
		return
	}
	fields := strings.Fields(c.GetHeader("Authorization"))
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		c.Header("WWW-Authenticate", "Bearer")
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"msg": "需要 Bearer Token"})
		return
	}
	// Apply a bound before AuthMiddleware, including configured external auth.
	if c.Request.Method == http.MethodPost {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	}
	c.Next()
}

// registerMCP uses the existing REST listener and authentication; it adds just
// one read-only MCP discovery tool. All business operations stay in REST.
func registerMCP(r *gin.Engine, auth gin.HandlerFunc) {
	handler := mcp.NewStreamableHTTPHandler(func(req *http.Request) *mcp.Server {
		info := mcpInfo(req)
		srv := mcp.NewServer(&mcp.Implementation{Name: "owl", Title: "Owl", Version: "1.0.0"}, nil)
		mcp.AddTool(srv, &mcp.Tool{Name: "get_api_docs", Description: "Get Owl REST API base URL and authenticated OpenAPI document links. Use the same Bearer token in direct REST requests.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, mcpAPIInfo, error) {
			return nil, info, nil
		})
		return srv
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 64 << 10})
	protected := http.NewCrossOriginProtection().Handler(handler)
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		r.Handle(method, "/mcp", requireMCPBearer, auth, gin.WrapH(protected))
	}
	r.GET("/mcp/info", requireMCPBearer, auth, func(c *gin.Context) { c.JSON(http.StatusOK, mcpInfo(c.Request)) })
	r.GET("/api-docs", requireMCPBearer, auth, func(c *gin.Context) { c.JSON(http.StatusOK, mcpInfo(c.Request)) })
	r.GET("/api-docs/:name", requireMCPBearer, auth, func(c *gin.Context) {
		data, err := docs.ReadOpenAPI(c.Param("name"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Data(http.StatusOK, "application/yaml; charset=utf-8", data)
	})
}
