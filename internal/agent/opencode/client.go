package opencode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/cenkalti/backoff/v4"
)

type Config struct {
	BaseURL        string
	Username       string
	Password       string
	Provider       string
	Model          string
	AuthProvider   string
	APIKey         string
	RequestTimeout time.Duration
	Logger         *slog.Logger
}

const (
	modeUnknown int32 = iota
	modeV1
	modeV2
)

var (
	_ agent.Agent        = (*Client)(nil)
	_ agent.Bootstrapper = (*Client)(nil)
	_ agent.Steerer      = (*Client)(nil)
)

type Client struct {
	baseURL      string
	username     string
	password     string
	provider     string
	model        string
	authProvider string
	apiKey       string
	http         *http.Client
	stream       *http.Client
	log          *slog.Logger
	mode         atomic.Int32
}

func (c *Client) isV2() bool { return c.mode.Load() == modeV2 }

func (c *Client) Name() string { return "opencode" }

func New(cfg Config) *Client {
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Client{
		baseURL:      strings.TrimRight(cfg.BaseURL, "/"),
		username:     cfg.Username,
		password:     cfg.Password,
		provider:     cfg.Provider,
		model:        cfg.Model,
		authProvider: cfg.AuthProvider,
		apiKey:       cfg.APIKey,
		http:         &http.Client{Timeout: timeout},
		stream: &http.Client{
			// SSE connections are long-lived; the request context owns the
			// lifetime. A header timeout still catches a hung handshake.
			Transport: &http.Transport{ResponseHeaderTimeout: 30 * time.Second},
		},
		log: log,
	}
}

type httpError struct {
	Method string
	URL    string
	Status int
	Body   string
}

func (e *httpError) Error() string {
	body := strings.TrimSpace(e.Body)
	if len(body) > 800 {
		body = body[:800] + "…"
	}
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.URL, e.Status, body)
}

// Unwrap lets callers classify a 404 with errors.Is(err, agent.ErrNotFound)
// without depending on this package.
func (e *httpError) Unwrap() error {
	if e.Status == http.StatusNotFound {
		return agent.ErrNotFound
	}
	return nil
}

func isNotFound(err error) bool { return agent.IsNotFound(err) }

func isConflict(err error) bool {
	var he *httpError
	return errors.As(err, &he) && he.Status == http.StatusConflict
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode %s %s: %w", method, path, err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.username != "" || c.password != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, u, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &httpError{Method: method, URL: u, Status: resp.StatusCode, Body: string(raw)}
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s %s: %w", method, path, err)
	}
	return nil
}

type healthResponse struct {
	Healthy bool   `json:"healthy"`
	Version string `json:"version"`
}

func (c *Client) Health(ctx context.Context) (string, error) {
	switch c.mode.Load() {
	case modeV2:
		return c.healthV2(ctx)
	case modeV1:
		return c.healthV1(ctx)
	}
	// Probe both generations once. OpenCode 2.x serves the web UI on the old
	// /global/health path, so a 200 is not enough; the body must decode.
	v1, errV1 := c.healthV1(ctx)
	if errV1 == nil {
		c.mode.Store(modeV1)
		return v1, nil
	}
	v2, errV2 := c.healthV2(ctx)
	if errV2 == nil {
		c.mode.Store(modeV2)
		return v2, nil
	}
	return "", fmt.Errorf("kernel health check failed: v1: %v; v2: %w", errV1, errV2)
}

func (c *Client) healthV1(ctx context.Context) (string, error) {
	var out healthResponse
	if err := c.do(ctx, http.MethodGet, "/global/health", nil, nil, &out); err != nil {
		return "", err
	}
	if !out.Healthy {
		return out.Version, errors.New("kernel reports unhealthy")
	}
	return out.Version, nil
}

func (c *Client) healthV2(ctx context.Context) (string, error) {
	var out struct {
		Version string `json:"version"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/info", nil, nil, &out); err != nil {
		return "", err
	}
	if out.Version == "" {
		return "", errors.New("kernel returned no version")
	}
	return out.Version, nil
}

func (c *Client) CreateSession(ctx context.Context, title, directory string) (agent.Session, error) {
	if c.isV2() {
		return c.createSessionV2(ctx, title, directory)
	}
	query := url.Values{}
	if directory != "" {
		query.Set("directory", directory)
	}
	var out struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Directory string `json:"directory"`
	}
	err := c.do(ctx, http.MethodPost, "/session", query, map[string]any{"title": title}, &out)
	if isNotFound(err) {
		// Some 1.x builds expose the v2 surface only. Try it with the v2 body.
		session, v2Err := c.createSessionV2(ctx, title, directory)
		if v2Err == nil {
			c.mode.Store(modeV2)
		}
		return session, v2Err
	}
	if err != nil {
		return agent.Session{}, err
	}
	if out.ID == "" {
		return agent.Session{}, errors.New("kernel returned an empty session id")
	}
	return agent.Session{ID: out.ID, Title: out.Title, Directory: out.Directory}, nil
}

func (c *Client) createSessionV2(ctx context.Context, title, directory string) (agent.Session, error) {
	body := map[string]any{"title": title}
	if directory != "" {
		body["location"] = map[string]string{"directory": directory}
	}
	if provider, model, ok := c.modelRef(); ok {
		body["model"] = map[string]string{"id": model, "providerID": provider}
	}
	var out struct {
		Data struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			Location struct {
				Directory string `json:"directory"`
			} `json:"location"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/session", nil, body, &out); err != nil {
		return agent.Session{}, err
	}
	if out.Data.ID == "" {
		return agent.Session{}, errors.New("kernel returned an empty session id")
	}
	return agent.Session{ID: out.Data.ID, Title: out.Data.Title, Directory: out.Data.Location.Directory}, nil
}

func (c *Client) modelRef() (provider, model string, ok bool) {
	if c.model == "" {
		return "", "", false
	}
	provider, model = c.provider, c.model
	if before, after, found := strings.Cut(c.model, "/"); found {
		provider, model = before, after
	}
	return provider, model, model != ""
}

type promptPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type promptModel struct {
	ProviderID string `json:"providerID"`
	ModelID    string `json:"modelID"`
}

type promptRequest struct {
	Parts []promptPart `json:"parts"`
	Model *promptModel `json:"model,omitempty"`
}

type promptV2Request struct {
	Text     string `json:"text"`
	Delivery string `json:"delivery,omitempty"`
}

func (c *Client) Prompt(ctx context.Context, session agent.Session, text string) error {
	sessionID := session.ID
	escaped := url.PathEscape(sessionID)
	if c.isV2() {
		path := "/api/session/" + escaped + "/prompt"
		return c.do(ctx, http.MethodPost, path, nil, promptV2Request{Text: text}, nil)
	}
	body := promptRequest{Parts: []promptPart{{Type: "text", Text: text}}}
	if provider, model, ok := c.modelRef(); ok {
		body.Model = &promptModel{ProviderID: provider, ModelID: model}
	}
	path := "/session/" + escaped + "/prompt_async"
	return c.do(ctx, http.MethodPost, path, nil, body, nil)
}

// Steer asks OpenCode 2.x to deliver a message into the active execution
// before its next model call. OpenCode 1.x has no inbox delivery controls.
func (c *Client) Steer(ctx context.Context, session agent.Session, text string) error {
	if !c.isV2() {
		return agent.ErrSteerUnsupported
	}
	path := "/api/session/" + url.PathEscape(session.ID) + "/prompt"
	return c.do(ctx, http.MethodPost, path, nil, promptV2Request{Text: text, Delivery: "steer"}, nil)
}

func (c *Client) Abort(ctx context.Context, sessionID string) error {
	escaped := url.PathEscape(sessionID)
	if c.isV2() {
		path := "/api/session/" + escaped + "/interrupt"
		return c.do(ctx, http.MethodPost, path, nil, nil, nil)
	}
	path := "/session/" + escaped + "/abort"
	return c.do(ctx, http.MethodPost, path, nil, nil, nil)
}

// Compact asks the kernel to summarize the session history in place. The
// kernel queues the work and returns immediately; completion arrives as
// session.compaction.* events. The endpoint requires a JSON object, not an
// empty body.
func (c *Client) Compact(ctx context.Context, sessionID string) error {
	if !c.isV2() {
		return agent.ErrCompactUnsupported
	}
	path := "/api/session/" + url.PathEscape(sessionID) + "/compact"
	return c.do(ctx, http.MethodPost, path, nil, struct{}{}, nil)
}

func (c *Client) ResolvePermission(ctx context.Context, p agent.Permission, decision string) error {
	switch decision {
	case "allow", "approve", "approved":
		decision = "once"
	case "deny", "reject", "rejected":
		decision = "reject"
	case "once", "always":
	default:
		decision = "once"
	}
	if p.ID == "" {
		return errors.New("permission id is empty")
	}

	v2API := func() error {
		path := "/api/session/" + url.PathEscape(p.SessionID) + "/permission/" + url.PathEscape(p.ID) + "/reply"
		return c.do(ctx, http.MethodPost, path, nil, map[string]string{"decision": decision}, nil)
	}
	experimental := func() error {
		path := "/permission/" + url.PathEscape(p.ID) + "/reply"
		return c.do(ctx, http.MethodPost, path, nil, map[string]string{"reply": decision}, nil)
	}
	legacy := func() error {
		path := "/session/" + url.PathEscape(p.SessionID) + "/permissions/" + url.PathEscape(p.ID)
		return c.do(ctx, http.MethodPost, path, nil, map[string]string{"response": decision}, nil)
	}

	primary, fallback := legacy, v2API
	if c.isV2() {
		primary, fallback = v2API, legacy
	} else if p.V2 {
		primary, fallback = experimental, legacy
	}
	err := primary()
	if err == nil || !isNotFound(err) {
		return err
	}
	if fallbackErr := fallback(); fallbackErr != nil {
		return fmt.Errorf("resolve permission: %v; fallback: %w", err, fallbackErr)
	}
	return nil
}

type apiMessage struct {
	Info struct {
		Role string `json:"role"`
	} `json:"info"`
	Parts []struct {
		Type      string `json:"type"`
		Text      string `json:"text"`
		Synthetic bool   `json:"synthetic"`
		Ignored   bool   `json:"ignored"`
	} `json:"parts"`
}

func (c *Client) ReplyForm(ctx context.Context, sessionID, formID string, answer map[string]any) error {
	if !c.isV2() {
		return agent.ErrFormUnsupported
	}
	path := "/api/session/" + url.PathEscape(sessionID) + "/form/" + url.PathEscape(formID) + "/reply"
	return c.do(ctx, http.MethodPost, path, nil, map[string]any{"answer": answer}, nil)
}

func (c *Client) CancelForm(ctx context.Context, sessionID, formID string) error {
	escapedSession, escapedForm := url.PathEscape(sessionID), url.PathEscape(formID)
	if c.isV2() {
		path := "/api/session/" + escapedSession + "/form/" + escapedForm
		err := c.do(ctx, http.MethodDelete, path, nil, nil, nil)
		if isNotFound(err) {
			return nil
		}
		return err
	}
	// 1.x calls the same concept a question.
	err := c.do(ctx, http.MethodPost, "/question/"+escapedForm+"/reject", nil, nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

// PendingForms lists the forms the kernel is still waiting on. A form whose
// owner died with a previous process blocks the whole session, so the service
// clears these before starting a new prompt.
func (c *Client) PendingForms(ctx context.Context, sessionID string) ([]agent.Form, error) {
	if !c.isV2() {
		return nil, agent.ErrFormUnsupported
	}
	var raw struct {
		Data []json.RawMessage `json:"data"`
	}
	path := "/api/session/" + url.PathEscape(sessionID) + "/form"
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &raw); err != nil {
		return nil, err
	}
	forms := make([]agent.Form, 0, len(raw.Data))
	for _, item := range raw.Data {
		form := parseForm(parseObject(item))
		if form == nil || form.ID == "" {
			continue
		}
		forms = append(forms, *form)
	}
	return forms, nil
}

// SessionInfo reports the kernel's cumulative cost and tokens for a session.
// It is the cost baseline for the current run and restores stats after a
// workbench restart.
func (c *Client) SessionInfo(ctx context.Context, sessionID string) (agent.SessionUsage, error) {
	if !c.isV2() {
		return agent.SessionUsage{}, agent.ErrUsageUnsupported
	}
	path := "/api/session/" + url.PathEscape(sessionID)
	var raw struct {
		Data struct {
			Cost   float64          `json:"cost"`
			Tokens agent.TokenUsage `json:"tokens"`
			Model  agent.ModelRef   `json:"model"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &raw); err != nil {
		return agent.SessionUsage{}, err
	}
	return agent.SessionUsage{Cost: raw.Data.Cost, Tokens: raw.Data.Tokens, Model: raw.Data.Model}, nil
}

func (c *Client) Messages(ctx context.Context, sessionID string) ([]agent.Message, error) {
	escaped := url.PathEscape(sessionID)
	if c.isV2() {
		return c.messagesV2(ctx, escaped)
	}
	path := "/session/" + escaped + "/message"
	var raw []apiMessage
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]agent.Message, 0, len(raw))
	for _, m := range raw {
		var b strings.Builder
		for _, p := range m.Parts {
			if p.Type == "text" && !p.Synthetic && !p.Ignored {
				b.WriteString(p.Text)
			}
		}
		out = append(out, agent.Message{Role: m.Info.Role, Text: b.String()})
	}
	return out, nil
}

func (c *Client) messagesV2(ctx context.Context, escapedSessionID string) ([]agent.Message, error) {
	path := "/api/session/" + escapedSessionID + "/message"
	var raw struct {
		Data []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Time struct {
				Created float64 `json:"created"`
			} `json:"time"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &raw); err != nil {
		return nil, err
	}
	sort.SliceStable(raw.Data, func(i, j int) bool {
		return raw.Data[i].Time.Created < raw.Data[j].Time.Created
	})
	out := make([]agent.Message, 0, len(raw.Data))
	for _, m := range raw.Data {
		text := m.Text
		if m.Type == "assistant" {
			var b strings.Builder
			for _, part := range m.Content {
				if part.Type == "text" && part.Text != "" {
					b.WriteString(part.Text)
				}
			}
			text = b.String()
		}
		out = append(out, agent.Message{Role: m.Type, Text: text})
	}
	return out, nil
}

type providerResponse struct {
	Providers []struct {
		ID     string                     `json:"id"`
		Name   string                     `json:"name"`
		Models map[string]json.RawMessage `json:"models"`
	} `json:"providers"`
}

func (c *Client) ListProviders(ctx context.Context) ([]agent.Provider, error) {
	if c.isV2() {
		return c.listProvidersV2(ctx)
	}
	var out providerResponse
	if err := c.do(ctx, http.MethodGet, "/config/providers", nil, nil, &out); err != nil {
		return nil, err
	}
	providers := make([]agent.Provider, 0, len(out.Providers))
	for _, p := range out.Providers {
		models := make([]agent.Model, 0, len(p.Models))
		for id := range p.Models {
			models = append(models, agent.Model{ID: id, Name: id})
		}
		sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
		providers = append(providers, agent.Provider{ID: p.ID, Name: p.Name, Models: models})
	}
	sort.Slice(providers, func(i, j int) bool { return providers[i].ID < providers[j].ID })
	return providers, nil
}

type modelCost struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
	Cache  struct {
		Read  float64 `json:"read"`
		Write float64 `json:"write"`
	} `json:"cache"`
}

func (c *Client) listProvidersV2(ctx context.Context) ([]agent.Provider, error) {
	var raw struct {
		Data []struct {
			ID         string `json:"id"`
			ModelID    string `json:"modelID"`
			ProviderID string `json:"providerID"`
			Name       string `json:"name"`
			Enabled    bool   `json:"enabled"`
			Limit      struct {
				Context int64 `json:"context"`
			} `json:"limit"`
			Cost []modelCost `json:"cost"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/model", nil, nil, &raw); err != nil {
		return nil, err
	}
	byProvider := make(map[string][]agent.Model)
	for _, m := range raw.Data {
		id := m.ModelID
		if id == "" {
			id = m.ID
		}
		byProvider[m.ProviderID] = append(byProvider[m.ProviderID], agent.Model{
			ID:           id,
			Name:         m.Name,
			ContextLimit: m.Limit.Context,
			Free:         isFreeCost(m.Cost),
		})
	}
	providers := make([]agent.Provider, 0, len(byProvider))
	for id, models := range byProvider {
		sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
		providers = append(providers, agent.Provider{ID: id, Name: id, Models: models})
	}
	sort.Slice(providers, func(i, j int) bool { return providers[i].ID < providers[j].ID })
	return providers, nil
}

func isFreeCost(cost []modelCost) bool {
	if len(cost) == 0 {
		return false
	}
	for _, c := range cost {
		if c.Input != 0 || c.Output != 0 || c.Cache.Read != 0 || c.Cache.Write != 0 {
			return false
		}
	}
	return true
}

// Bootstrap installs the configured provider key into the kernel once. It
// implements agent.Bootstrapper so the service does not need OpenCode-specific
// credential settings.
func (c *Client) Bootstrap(ctx context.Context) error {
	if c.authProvider == "" || c.apiKey == "" {
		return nil
	}
	if err := c.SetAuth(ctx, c.authProvider, c.apiKey); err != nil {
		return fmt.Errorf("install %s credentials: %w", c.authProvider, err)
	}
	c.log.Info("kernel credentials installed", "provider", c.authProvider)
	return nil
}

func (c *Client) SetAuth(ctx context.Context, providerID, apiKey string) error {
	if providerID == "" || apiKey == "" {
		return nil
	}
	if c.isV2() {
		return c.setAuthV2(ctx, providerID, apiKey)
	}
	path := "/auth/" + url.PathEscape(providerID)
	return c.do(ctx, http.MethodPut, path, nil, map[string]string{"type": "api", "key": apiKey}, nil)
}

func (c *Client) setAuthV2(ctx context.Context, providerID, apiKey string) error {
	var existing struct {
		Data []struct {
			IntegrationID string `json:"integrationID"`
			Active        bool   `json:"active"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/credential", nil, nil, &existing); err == nil {
		for _, cred := range existing.Data {
			if cred.IntegrationID == providerID && cred.Active {
				return nil
			}
		}
	}
	body := map[string]any{
		"integrationID": providerID,
		"label":         "workbench",
		"value":         map[string]string{"type": "key", "key": apiKey},
		"activate":      true,
	}
	err := c.do(ctx, http.MethodPost, "/api/credential", nil, body, nil)
	if isConflict(err) {
		return nil
	}
	return err
}

// Stream connects to /global/event and keeps reconnecting until ctx ends. A
// stream.connected event is emitted after every successful handshake so the
// service can resynchronize active runs that may have missed events.
func (c *Client) Stream(ctx context.Context) <-chan agent.Event {
	ch := make(chan agent.Event, 256)
	go func() {
		defer close(ch)
		bo := backoff.NewExponentialBackOff()
		bo.InitialInterval = 500 * time.Millisecond
		bo.MaxInterval = 15 * time.Second
		bo.MaxElapsedTime = 0
		for {
			started := time.Now()
			err := c.streamOnce(ctx, ch)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				c.log.Warn("kernel event stream disconnected", "error", err)
			}
			if time.Since(started) > 30*time.Second {
				bo.Reset()
			}
			wait := bo.NextBackOff()
			if wait == backoff.Stop {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()
	return ch
}

func (c *Client) streamOnce(ctx context.Context, ch chan<- agent.Event) error {
	path := "/global/event"
	if c.isV2() {
		path = "/api/event"
	}
	u := c.baseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if c.username != "" || c.password != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.stream.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", u, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return &httpError{Method: http.MethodGet, URL: u, Status: resp.StatusCode, Body: string(raw)}
	}
	send(ctx, ch, agent.Event{Type: agent.EventConnected})

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
	var data []string
	flush := func() {
		if len(data) == 0 {
			return
		}
		payload := strings.Join(data, "\n")
		data = data[:0]
		ev, ok := normalizeEvent([]byte(payload))
		if ok {
			send(ctx, ch, ev)
		}
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			continue
		}
		// event:, id:, retry: are not needed; the payload carries its type.
	}
	flush()
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}

func send(ctx context.Context, ch chan<- agent.Event, ev agent.Event) {
	select {
	case <-ctx.Done():
	case ch <- ev:
	}
}
