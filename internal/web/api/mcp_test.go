package api

import (
	"encoding/json"
	"github.com/gowvp/owl/internal/core/apitoken"
	"github.com/gowvp/owl/internal/core/apitoken/stores/apitokencache"
	"github.com/gowvp/owl/internal/core/apitoken/stores/apitokendb"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/gowvp/owl/internal/conf"
	"github.com/ixugo/goddd/pkg/web"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type mcpTokenTransport struct{ token string }

func (tr mcpTokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+tr.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestMCPDiscoveryAndRESTToken(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	repo, err := apitokendb.NewDB(db)
	if err != nil {
		t.Fatal(err)
	}
	cache := apitokencache.NewCache(repo)
	core := apitoken.NewCore(cache)
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = t.TempDir()
	cfg.Server.Username = "mcp-fixture"
	cfg.Server.Password = "fixture"
	uc := Usecase{Conf: &cfg, DB: db, APITokenCore: core}
	auth := NewUserAPI(&cfg).requireInitialized(AuthMiddlewareWithAPIToken(cfg.Server.HTTP.JwtSecret, cfg.Server.HTTP.APISecret, "", cfg.Server.Username, core.Validate))
	r := gin.New()
	registerMCP(r, auth)
	RegisterUser(r, NewUserAPI(&cfg), auth)
	uc.registerSimulator(r, auth)
	t.Cleanup(uc.simulator.Close)
	r.POST("/api_tokens", auth, web.WrapH(uc.createAPIToken))
	r.POST("/api_tokens/:id/revoke", auth, web.WrapH(uc.revokeAPIToken))
	srv := httptest.NewServer(r)
	defer srv.Close()
	request := func(method, path, token, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(path, "/mcp") || strings.HasPrefix(path, "/api-docs") || strings.HasPrefix(path, "/install/mcp") {
			if resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatal("missing no-store")
			}
		}
		return resp.StatusCode, data
	}
	// Installing only exposes static instructions, never authenticated discovery.
	installCode, installBody := request("GET", "/install/mcp", "", "")
	if installCode != 200 || !strings.Contains(string(installBody), "Streamable HTTP") ||
		!strings.Contains(string(installBody), "向用户索取") || !strings.Contains(string(installBody), "get_api_docs") ||
		strings.Contains(string(installBody), cfg.Server.HTTP.APISecret) || strings.Contains(string(installBody), "openapi_index") {
		t.Fatal("incorrect public installation instructions")
	}
	forged := httptest.NewRequest(http.MethodGet, "/install/mcp", nil)
	forged.Host = "evil.invalid:9999"
	forged.Header.Set("X-Forwarded-Host", "evil.invalid")
	forged.Header.Set("X-Forwarded-Proto", "https")
	forged.Header.Set("Authorization", "Bearer synthetic-secret")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, forged)
	if rec.Code != 200 || rec.Body.String() != string(installBody) || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatal("public install reflected host, header or auth")
	}
	if code, body := request("GET", "/install/mcp?token=synthetic-secret", "", ""); code != 400 || strings.Contains(string(body), "synthetic-secret") {
		t.Fatal("install URL token was not rejected")
	}
	for _, token := range []string{"", "invalid-token"} {
		for _, path := range []string{"/mcp", "/mcp/info", "/api-docs", "/api-docs/ipc.go.yaml"} {
			method, body := "GET", ""
			if path == "/mcp" {
				method = "POST"
				body = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
			}
			code, data := request(method, path, token, body)
			if code != 401 || strings.Contains(string(data), "get_api_docs") || strings.Contains(string(data), "openapi_index") {
				t.Fatalf("unauthorized leak: %s %d", path, code)
			}
		}
	}
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	code, data := request("POST", "/api_tokens", cfg.Server.HTTP.APISecret, `{"name":"MCP fixture","expires_at":"`+expires+`","ip_whitelist":["127.0.0.1"]}`)
	var created struct {
		ID    int64
		Token string
	}
	if code != 200 || json.Unmarshal(data, &created) != nil || !strings.HasPrefix(created.Token, "owl-") {
		t.Fatal("fixture token creation failed")
	}
	token := created.Token
	if code, _ := request("PUT", "/users", token, `{"data":"cannot-change"}`); code != 403 {
		t.Fatalf("API token credential mutation not forbidden: %d", code)
	}
	username, password := cfg.Credentials()
	if username != "mcp-fixture" || password != "fixture" {
		t.Fatal("credentials changed")
	}
	restricted, err := core.Create(t.Context(), &apitoken.CreateInput{Name: "restricted", ExpiresAt: time.Now().Add(time.Hour), IPWhitelist: []string{"192.0.2.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	forgedIP, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/mcp/info", nil)
	if err != nil {
		t.Fatal(err)
	}
	forgedIP.Header.Set("Authorization", "Bearer "+restricted.Token)
	forgedIP.Header.Set("X-Forwarded-For", "192.0.2.1")
	forgedIP.Header.Set("X-Real-IP", "192.0.2.1")
	forgedIPResp, err := http.DefaultClient.Do(forgedIP)
	if err != nil {
		t.Fatal(err)
	}
	forgedIPResp.Body.Close()
	if forgedIPResp.StatusCode != 401 {
		t.Fatal("forged forwarded IP allowed")
	}
	for _, method := range []string{"GET", "DELETE"} {
		if code, _ := request(method, "/mcp", token, ""); code != http.StatusMethodNotAllowed {
			t.Fatalf("stateless %s status: %d", method, code)
		}
	}
	cross, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	cross.Header.Set("Authorization", "Bearer "+token)
	cross.Header.Set("Origin", "https://example.invalid")
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	cross.Header.Set("Content-Type", "application/json")
	cross.Header.Set("Accept", "application/json, text/event-stream")
	crossResp, err := http.DefaultClient.Do(cross)
	if err != nil {
		t.Fatal(err)
	}
	crossResp.Body.Close()
	if crossResp.StatusCode != 403 {
		t.Fatalf("cross-origin MCP allowed: %d", crossResp.StatusCode)
	}
	if code, _ := request("POST", "/mcp", token, strings.Repeat(" ", (64<<10)+1)); code != 413 {
		t.Fatalf("oversize MCP body status: %d", code)
	}
	if code, _ := request("GET", "/mcp/info?token="+token, "", ""); code != 400 {
		t.Fatal("query token accepted")
	}
	transport := &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: mcpTokenTransport{token}}, DisableStandaloneSSE: true, MaxRetries: -1}
	client := mcp.NewClient(&mcp.Implementation{Name: "owl-test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "get_api_docs" {
		t.Fatalf("wrong tools: %v %v", tools, err)
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_api_docs"})
	if err != nil || result.IsError {
		t.Fatalf("MCP call: %v", err)
	}
	encoded, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var info mcpAPIInfo
	if err = json.Unmarshal(encoded, &info); err != nil {
		t.Fatal(err)
	}
	if info.MCPURL != srv.URL+"/mcp" || info.APIBaseURL != srv.URL || info.OpenAPIIndex != srv.URL+"/api-docs" || len(info.Documents) < 14 || strings.Contains(string(encoded), token) || strings.Contains(string(encoded), cfg.Server.HTTP.APISecret) {
		t.Fatal("wrong MCP discovery or token leak")
	}
	for _, doc := range info.Documents {
		if !strings.HasPrefix(doc.URL, srv.URL+"/api-docs/") {
			t.Fatal("bad docs host")
		}
		code, raw := request("GET", strings.TrimPrefix(doc.URL, srv.URL), token, "")
		if code != 200 || !strings.HasPrefix(string(raw), "openapi:") {
			t.Fatalf("missing docs %s %d", doc.Name, code)
		}
	}
	code, data = request("GET", "/simulator", token, "")
	if code != 200 || !strings.Contains(string(data), "Config") || strings.Contains(string(data), token) {
		t.Fatal("actual REST use with same token failed")
	}
	code, _ = request("GET", "/api-docs/not-found.yaml", token, "")
	if code != 404 {
		t.Fatal("nonexistent docs unexpectedly accessible")
	}
	code, _ = request("POST", "/api_tokens/"+strconv.FormatInt(created.ID, 10)+"/revoke", cfg.Server.HTTP.APISecret, "")
	if code != 200 {
		t.Fatal("token revoke failed")
	}
	if code, _ = request("GET", "/mcp/info", token, ""); code != 401 {
		t.Fatal("revoked token continued to access MCP")
	}
	if code, _ = request("GET", "/api-docs/ipc.go.yaml", token, ""); code != 401 {
		t.Fatal("revoked token continued to access docs")
	}
}
