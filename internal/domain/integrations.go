package domain

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"math"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jaymart1983/homelab-ops/platform/pkg/ai"
	"github.com/jaymart1983/homelab-ops/platform/pkg/jobs"
)

const (
	defaultGeminiModel      = "gemini-3.8-flash"
	gmailIMAPHost           = "imap.gmail.com"
	gmailIMAPPort           = 993
	googleOAuthTokenURL     = "https://oauth2.googleapis.com/token"
	gmailAPIBase            = "https://gmail.googleapis.com/gmail/v1/users/me"
	maxIntakeUploadBytes    = 15 * 1024 * 1024
	maxGmailMessagesPerSync = 15
)

var availableGeminiModels = []string{
	"gemini-3.8-flash",
	"gemini-3.5-flash-lite",
	"gemini-3.5-flash",
	"gemini-4-hydrogen",
	"gemini-4-neon",
}

var (
	reCodeFence       = regexp.MustCompile(`(?is)^` + "```" + `(?:json)?\s*|\s*` + "```" + `$`)
	reRegexHint       = regexp.MustCompile(`[|^$*+?\[\]()]|\\[dwsb]`)
	reCCToken         = regexp.MustCompile(`(^|[\s\-_])cc($|[\s\-_])`)
	reCDToken         = regexp.MustCompile(`(^|[\s\-_])cd($|[\s\-_])`)
	reNonAlnum        = regexp.MustCompile(`[^A-Za-z0-9]+`)
	reBadNameChars    = regexp.MustCompile("[\ufffd®™]+")
	reMultiSpace      = regexp.MustCompile(`[ \t]+`)
	reMultiWS         = regexp.MustCompile(`\s+`)
	reStoreNum        = regexp.MustCompile(`[#*]\s*\d+`)
	reMerchantNoise   = regexp.MustCompile(`\b(inc|llc|corp|co|store|pos|debit|purchase|card|ach|web|pmt)\b`)
	reMerchantNonAln  = regexp.MustCompile(`[^a-z0-9\s]+`)
	reStyleScript     = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(?:script|style)>`)
	reHTMLTag         = regexp.MustCompile(`<[^>]+>`)
	reMultiNL         = regexp.MustCompile(`\n{3,}`)
	reIMAPExists      = regexp.MustCompile(`(?i)^\*\s+(\d+)\s+EXISTS\b`)
	reIMAPLiteral     = regexp.MustCompile(`\{(\d+)\}$`)
	validIntakeTypes  = map[string]bool{"paystub": true, "tax_form": true, "receipt": true, "bill_statement": true}
	validHintTypes    = map[string]bool{"auto": true, "paystub": true, "receipt": true, "tax_form": true, "bill_statement": true}
	validSources      = map[string]bool{"camera": true, "upload": true, "gmail": true}
	validPaystubSecs  = map[string]bool{"earning": true, "pretax": true, "tax": true, "posttax": true, "employer": true}
	validBillLineTyps = map[string]bool{"plan": true, "device": true, "tax_fee": true, "discount": true, "usage": true, "charge": true}
	validSeverities   = map[string]bool{"info": true, "tip": true, "warning": true, "alert": true}
	allowedGmailMimes = map[string]bool{
		"application/pdf": true, "image/jpeg": true, "image/png": true, "image/webp": true,
	}
	extToUploadMime = map[string]string{
		".pdf":  "application/pdf",
		".jpg":  "image/jpeg",
		".jpeg": "image/jpeg",
		".png":  "image/png",
		".webp": "image/webp",
		".heic": "image/heic",
		".heif": "image/heif",
		".gif":  "image/gif",
		".txt":  "text/plain",
		".csv":  "text/csv",
	}
	genericCategoryHints = map[string]bool{
		"other": true, "misc": true, "miscellaneous": true, "unknown": true, "uncategorized": true,
		"general": true, "n/a": true, "na": true, "none": true, "item": true, "items": true,
		"tax": true, "fee": true, "fees": true, "discount": true, "total": true, "subtotal": true,
	}
	validThemes = map[string]bool{
		"midnight-emerald": true, "obsidian-violet": true, "nordic-slate": true,
		"daylight-clean": true, "warm-parchment": true, "system": true, "light": true, "dark": true,
	}
)

const intakeListCols = `
	id, source, hint_type, detected_type, filename, mime_type,
	raw_text, user_instructions, status, extracted_json, confidence,
	error_message, target_table, target_id,
	(file_bytes_b64 <> '') AS has_file,
	created_at, updated_at
`

// ============================================================================
// Route Registration (Settings, SimpleFIN, Gmail, Intake, AI Review)
// ============================================================================

func (d *Domain) registerIntegrationAndSettingsRoutes(mux *http.ServeMux) {
	// Status & Sync Runs
	mux.Handle("GET /api/settings/status", d.authWrap(d.handleGetIntegrationsStatus))
	mux.Handle("GET /api/sync/runs", d.authWrap(d.handleListSyncRuns))

	// SimpleFIN Claim & Manual Sync
	mux.Handle("POST /api/settings/simplefin/claim", d.adminWrap(d.handleClaimSimpleFIN))
	mux.Handle("POST /api/sync/simplefin", d.authWrap(d.handleTriggerSimpleFINSync))

	// Household Preferences
	mux.Handle("GET /api/settings/preferences", d.authWrap(d.handleGetPreferences))
	mux.Handle("PUT /api/settings/preferences", d.authWrap(d.handleUpdatePreferences))

	// Internal Worker AI Settings & Budget Review
	mux.Handle("GET /api/settings/ai", d.authWrap(d.handleGetAISettings))
	mux.Handle("PUT /api/settings/ai", d.adminWrap(d.handleUpdateAISettings))
	mux.Handle("POST /api/ai/budget-review", d.authWrap(d.handleTriggerBudgetReview))

	// Dual-Account Gmail Settings & Sync (slot 1/2)
	mux.Handle("GET /api/settings/gmail", d.authWrap(d.handleGetGmailSettings))
	mux.Handle("PUT /api/settings/gmail/{slot}", d.adminWrap(d.handleUpsertGmailSlot))
	mux.Handle("DELETE /api/settings/gmail/{slot}", d.adminWrap(d.handleDeleteGmailSlot))
	mux.Handle("POST /api/settings/gmail/{slot}/test", d.authWrap(d.handleTestGmailSlot))
	mux.Handle("POST /api/settings/gmail/sync", d.authWrap(d.handleSyncGmailNow))

	// Unified Camera / PDF / Text Intake Queue
	mux.Handle("POST /api/intake/upload", d.authWrap(d.handleUploadIntakeDocument))
	mux.Handle("GET /api/intake/documents", d.authWrap(d.handleListIntakeDocuments))
	mux.Handle("GET /api/intake/documents/{doc_id}", d.authWrap(d.handleGetIntakeDocument))
	mux.Handle("POST /api/intake/documents/{doc_id}/confirm", d.authWrap(d.handleConfirmIntakeDocument))
	mux.Handle("POST /api/intake/documents/{doc_id}/reprocess", d.authWrap(d.handleReprocessIntakeDocument))
	mux.Handle("DELETE /api/intake/documents/{doc_id}", d.authWrap(d.handleDeleteIntakeDocument))
}

// ============================================================================
// pkg/jobs Scheduler & Startup Tasks
// ============================================================================

// RegisterJobs wires all periodic background jobs into the MWAP job scheduler.
func (d *Domain) RegisterJobs() {
	if d.jobs == nil {
		return
	}

	syncIntervalMin := 360
	rawSyncInterval := strings.TrimSpace(os.Getenv("SYNC_INTERVAL_MINUTES"))
	if rawSyncInterval == "" {
		rawSyncInterval = strings.TrimSpace(os.Getenv("BUDGET_SYNC_INTERVAL_MINUTES"))
	}
	if rawSyncInterval != "" {
		if n, err := strconv.Atoi(rawSyncInterval); err == nil && n > 0 {
			syncIntervalMin = n
		}
	}
	if syncIntervalMin < 60 {
		syncIntervalMin = 60
	}

	d.jobs.Register(jobs.Job{
		Name:     "simplefin-sync",
		Interval: time.Duration(syncIntervalMin) * time.Minute,
		Run: func(ctx context.Context) error {
			return d.runScheduledSimpleFINCycle(ctx)
		},
	})

	plaidIntervalHours := 6
	if d.db != nil {
		if cfg := d.loadPlaidConfig(context.Background()); cfg.SyncIntervalHours > 0 {
			plaidIntervalHours = cfg.SyncIntervalHours
		}
	}
	d.jobs.Register(jobs.Job{
		Name:     "plaid-sync",
		Interval: time.Duration(plaidIntervalHours) * time.Hour,
		Run: func(ctx context.Context) error {
			_, err := d.syncAllPlaidItems(ctx)
			return err
		},
	})

	d.jobs.Register(jobs.Job{
		Name:     "reconciler",
		Interval: 60 * time.Minute,
		Run: func(ctx context.Context) error {
			_, err := d.runReconciler(ctx)
			return err
		},
	})

	d.jobs.Register(jobs.Job{
		Name:     "gmail-intake-sync",
		Interval: 30 * time.Minute,
		Run: func(ctx context.Context) error {
			if _, err := d.syncGmailConnections(ctx, nil); err != nil {
				d.logger.Warn("scheduled gmail sync error", "err", err)
			}
			d.drainQueuedIntakeDocs(ctx, 10)
			return nil
		},
	})

	d.jobs.Register(jobs.Job{
		Name:     "asset-valuations",
		Interval: 24 * time.Hour,
		Run: func(ctx context.Context) error {
			d.runDueAssetValuations(ctx, 3)
			return nil
		},
	})
}

// StartStartupTasks runs a throttled initial SimpleFIN sync (30-min guard via ops.sync_runs),
// reconciler pass, and queued intake drain in a background goroutine.
func (d *Domain) StartStartupTasks(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}

		taskCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()

		d.restorePlaidFromEnvIfConfigured(taskCtx)

		if err := d.runScheduledSimpleFINCycle(taskCtx); err != nil {
			d.logger.Warn("startup simplefin cycle finished with error", "err", err)
		}
		if _, err := d.syncGmailConnections(taskCtx, nil); err != nil {
			d.logger.Warn("startup gmail sync skipped/failed", "err", err)
		}
		d.drainQueuedIntakeDocs(taskCtx, 10)
		d.runDueAssetValuations(taskCtx, 3)
	}()
}

func (d *Domain) runScheduledSimpleFINCycle(ctx context.Context) error {
	accessURL := d.resolveAndMirrorSimpleFINURL(ctx)
	if accessURL != "" {
		if d.wasSimpleFINRecentlySynced(ctx, 30*time.Minute) {
			d.logger.Info("simplefin sync skipped (synced within last 30 minutes)")
		} else {
			res, err := d.syncSimpleFINToDB(ctx, accessURL, 42)
			if err != nil {
				d.logger.Error("simplefin sync failed", "err", err)
			} else {
				d.logger.Info("simplefin sync completed",
					"accounts_synced", res["accounts_synced"],
					"tx_added", res["transactions_added"],
					"tx_updated", res["transactions_updated"],
				)
			}
		}
	}

	if _, err := d.runReconciler(ctx); err != nil {
		return err
	}
	return nil
}

func (d *Domain) wasSimpleFINRecentlySynced(ctx context.Context, window time.Duration) bool {
	cutoff := time.Now().UTC().Add(-window)
	var one int
	err := d.db.QueryRow(ctx, `
		SELECT 1 FROM ops.sync_runs
		WHERE provider = 'simplefin'
		  AND status = 'succeeded'
		  AND finished_at > $1
		LIMIT 1
	`, cutoff).Scan(&one)
	return err == nil
}

func (d *Domain) drainQueuedIntakeDocs(ctx context.Context, limit int) int {
	apiKey, _ := d.resolveGeminiConfig(ctx)
	if !ai.IsConfigured(apiKey) {
		return 0
	}
	rows, err := d.db.Query(ctx, `
		SELECT id FROM ops.intake_documents
		WHERE status = 'queued'
		ORDER BY id ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return 0
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	processed := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		if _, err := d.processIntakeItem(ctx, id); err != nil {
			d.logger.Warn("intake doc processing failed", "doc_id", id, "err", err)
		} else {
			processed++
		}
	}
	return processed
}

func (d *Domain) runDueAssetValuations(ctx context.Context, limit int) int {
	apiKey, _ := d.resolveGeminiConfig(ctx)
	if !ai.IsConfigured(apiKey) {
		return 0
	}
	rows, err := d.db.Query(ctx, `
		SELECT ap.account_id
		FROM fin.asset_profiles ap
		JOIN fin.accounts a ON a.id = ap.account_id
		WHERE a.is_active = TRUE
		  AND ap.auto_valuate = TRUE
		  AND (ap.last_valuated_at IS NULL OR ap.last_valuated_at < NOW() - INTERVAL '28 days')
		LIMIT $1
	`, limit)
	if err != nil {
		return 0
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	count := 0
	for _, aid := range ids {
		if ctx.Err() != nil {
			break
		}
		if _, err := d.runAssetValuation(ctx, aid); err != nil {
			d.logger.Warn("scheduled asset valuation failed", "account_id", aid, "err", err)
		} else {
			count++
		}
	}
	return count
}

func (d *Domain) spawnIntakeProcessing(docID int64) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := d.processIntakeItem(ctx, docID); err != nil {
			d.logger.Warn("background intake processing failed", "doc_id", docID, "err", err)
		}
	}()
}

func (d *Domain) recordAudit(ctx context.Context, eventType, userID string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	raw, _ := json.Marshal(detail)
	var uid any
	if strings.TrimSpace(userID) != "" {
		uid = userID
	}
	_, _ = d.db.Exec(ctx, `
		INSERT INTO auth.audit_log (event_type, user_id, client_id, detail)
		VALUES ($1, $2, '', $3::jsonb)
	`, eventType, uid, string(raw))
}

// ============================================================================
// Gemini REST Multimodal Engine
// ============================================================================

type geminiCitation struct {
	Title string `json:"title"`
	URI   string `json:"uri"`
}

type aiThreadIDCtxKey struct{}

// withAIThreadID attaches a persistent AI chat thread identifier to ctx for X-MWAP-Thread-ID scoping.
func withAIThreadID(ctx context.Context, threadID string) context.Context {
	return context.WithValue(ctx, aiThreadIDCtxKey{}, strings.TrimSpace(threadID))
}

func aiThreadIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(aiThreadIDCtxKey{}).(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func (d *Domain) callGeminiRaw(
	ctx context.Context,
	systemPrompt string,
	parts []map[string]any,
	useSearch bool,
	jsonMode bool,
	timeout time.Duration,
) (map[string]any, string, []geminiCitation, string, error) {
	apiKey, model := d.resolveGeminiConfig(ctx)
	apiKey = strings.TrimSpace(apiKey)
	if !ai.IsConfigured(apiKey) {
		return nil, "", nil, "", errors.New("AI provider is not configured (neither agy bridge nor Gemini API key is available).")
	}
	model = strings.TrimSpace(model)
	if model == "" {
		model = defaultGeminiModel
	}

	genConfig := map[string]any{
		"temperature": 0.1,
	}
	if jsonMode && !useSearch {
		genConfig["responseMimeType"] = "application/json"
	}

	payload := map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": parts},
		},
		"generationConfig": genConfig,
	}
	if strings.TrimSpace(systemPrompt) != "" {
		payload["systemInstruction"] = map[string]any{
			"parts": []map[string]any{{"text": strings.TrimSpace(systemPrompt)}},
		}
	}
	if useSearch {
		payload["tools"] = []map[string]any{{"google_search": map[string]any{}}}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, "", nil, model, fmt.Errorf("marshal gemini payload: %w", err)
	}

	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	appSlug := "budget"
	if d.cfg != nil && strings.TrimSpace(d.cfg.AppSlug) != "" {
		appSlug = strings.TrimSpace(d.cfg.AppSlug)
	}
	opts := ai.GeminiCallOptions{
		Config:       ai.FromPlatformConfig(d.cfg),
		AppSlug:      appSlug,
		UserID:       currentAuthUserID(ctx),
		ThreadID:     aiThreadIDFromContext(ctx),
		GeminiAPIKey: apiKey,
		HTTPClient:   &http.Client{Timeout: timeout},
	}

	rawResp, err := ai.DoGeminiGenerateContent(reqCtx, opts, model, bodyBytes)
	if err != nil {
		return nil, "", nil, model, fmt.Errorf("AI request failed: %w", err)
	}
	respBody := rawResp.Body

	if rawResp.StatusCode >= 400 {
		errDetail := fmt.Sprintf("HTTP %d", rawResp.StatusCode)
		var errObj map[string]any
		if json.Unmarshal(respBody, &errObj) == nil {
			if eMap, ok := errObj["error"].(map[string]any); ok {
				if msg := toString(eMap["message"]); msg != "" {
					errDetail = fmt.Sprintf("HTTP %d: %s", rawResp.StatusCode, msg)
				}
			}
		}
		return nil, "", nil, model, fmt.Errorf("AI provider error (%s)", errDetail)
	}

	var data map[string]any
	if err := json.Unmarshal(respBody, &data); err != nil {
		return nil, "", nil, model, errors.New("Gemini API returned invalid JSON.")
	}

	cands, _ := data["candidates"].([]any)
	if len(cands) == 0 {
		blockReason := "no candidates returned"
		if pf, ok := data["promptFeedback"].(map[string]any); ok {
			if br := toString(pf["blockReason"]); br != "" {
				blockReason = br
			}
		}
		return nil, "", nil, model, fmt.Errorf("Gemini returned no content (%s).", blockReason)
	}

	first, _ := cands[0].(map[string]any)
	var chunks []string
	if content, ok := first["content"].(map[string]any); ok {
		if outParts, ok := content["parts"].([]any); ok {
			for _, p := range outParts {
				if pm, ok := p.(map[string]any); ok {
					if t := toString(pm["text"]); t != "" {
						chunks = append(chunks, t)
					}
				}
			}
		}
	}
	text := strings.TrimSpace(strings.Join(chunks, "\n"))
	citations := extractGeminiCitations(first)
	parsed := stripAndParseJSONMap(text)
	return parsed, text, citations, model, nil
}

func (d *Domain) callGeminiJSON(
	ctx context.Context,
	systemPrompt, userPrompt string,
	inlineMime string,
	inlineData []byte,
	useSearch bool,
) (map[string]any, string, error) {
	parts := make([]map[string]any, 0, 2)
	if len(inlineData) > 0 && strings.TrimSpace(inlineMime) != "" {
		parts = append(parts, map[string]any{
			"inlineData": map[string]any{
				"mimeType": strings.TrimSpace(inlineMime),
				"data":     base64.StdEncoding.EncodeToString(inlineData),
			},
		})
	}
	parts = append(parts, map[string]any{"text": userPrompt})

	parsed, rawText, _, _, err := d.callGeminiRaw(ctx, systemPrompt, parts, useSearch, !useSearch, 90*time.Second)
	if err != nil {
		return nil, rawText, err
	}
	if parsed == nil {
		return nil, rawText, errors.New("Gemini did not return a structured JSON object.")
	}
	return parsed, rawText, nil
}

func (d *Domain) callGeminiText(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	parts := []map[string]any{{"text": userPrompt}}
	_, rawText, _, _, err := d.callGeminiRaw(ctx, systemPrompt, parts, false, false, 60*time.Second)
	return rawText, err
}

func stripAndParseJSONMap(text string) map[string]any {
	cleaned := strings.TrimSpace(text)
	if cleaned == "" {
		return nil
	}
	cleaned = strings.TrimSpace(reCodeFence.ReplaceAllString(cleaned, ""))
	var m map[string]any
	if json.Unmarshal([]byte(cleaned), &m) == nil && m != nil {
		return m
	}
	start := strings.Index(cleaned, "{")
	end := strings.LastIndex(cleaned, "}")
	if start != -1 && end > start {
		if json.Unmarshal([]byte(cleaned[start:end+1]), &m) == nil && m != nil {
			return m
		}
	}
	return nil
}

func extractGeminiCitations(candidate map[string]any) []geminiCitation {
	meta, _ := candidate["groundingMetadata"].(map[string]any)
	chunks, _ := meta["groundingChunks"].([]any)
	seen := make(map[string]bool)
	out := make([]geminiCitation, 0)
	for _, ch := range chunks {
		cm, ok := ch.(map[string]any)
		if !ok {
			continue
		}
		web, ok := cm["web"].(map[string]any)
		if !ok {
			continue
		}
		uri := strings.TrimSpace(toString(web["uri"]))
		title := strings.TrimSpace(toString(web["title"]))
		if uri == "" || seen[uri] {
			continue
		}
		seen[uri] = true
		if title == "" {
			title = uri
		}
		out = append(out, geminiCitation{Title: title, URI: uri})
	}
	return out
}

// ============================================================================
// SimpleFIN Client & Sync Engine
// ============================================================================

type sfInstitution struct {
	ExternalOrgID string
	Name          string
	Domain        string
}

type sfAccount struct {
	ExternalID            string
	InstitutionExternalID string
	InstitutionName       string
	Name                  string
	Currency              string
	Balance               float64
	AvailableBalance      *float64
	BalanceDate           time.Time
	AccountType           string
	IsAsset               bool
}

type sfHolding struct {
	AccountExternalID string
	ExternalID        *string
	Symbol            string
	Description       string
	Shares            float64
	CostBasis         *float64
	MarketValue       float64
	AsOfDate          time.Time
}

type sfTransaction struct {
	AccountExternalID string
	ExternalID        string
	PostedDate        time.Time
	TransactedDate    *time.Time
	Amount            float64
	MerchantName      string
	Description       string
	IsPending         bool
	RawPayload        map[string]any
}

type sfFetchResult struct {
	Institutions []sfInstitution
	Accounts     []sfAccount
	Transactions []sfTransaction
	Holdings     []sfHolding
	Errors       []string
}

func sfValidateHTTPSURL(raw, label string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil, fmt.Errorf("Invalid %s: must be a valid https:// URL.", label)
	}
	return u, nil
}

func sfDecodeSetupToken(setupToken string) (string, error) {
	cleaned := reMultiWS.ReplaceAllString(strings.TrimSpace(setupToken), "")
	if cleaned == "" {
		return "", errors.New("Setup token is empty.")
	}
	var decoded []byte
	var err error
	decoded, err = base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(cleaned)
	}
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(cleaned)
	}
	if err != nil {
		decoded, err = base64.RawURLEncoding.DecodeString(cleaned)
	}
	if err != nil {
		return "", errors.New("Setup token is not valid Base64 UTF-8.")
	}
	claimURL := strings.TrimSpace(string(decoded))
	if _, err := sfValidateHTTPSURL(claimURL, "SimpleFIN claim URL"); err != nil {
		return "", err
	}
	return claimURL, nil
}

func (d *Domain) sfClaimSetupToken(ctx context.Context, setupToken string) (string, error) {
	claimURL, err := sfDecodeSetupToken(setupToken)
	if err != nil {
		return "", err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, claimURL, nil)
	if err != nil {
		return "", fmt.Errorf("Failed to build SimpleFIN claim request: %w", err)
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("Failed to contact SimpleFIN claim URL: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusForbidden {
		return "", errors.New("SimpleFIN setup token was rejected (403): already claimed or expired.")
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("SimpleFIN claim failed with HTTP %d.", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if err != nil {
		return "", fmt.Errorf("Failed to read SimpleFIN claim response: %w", err)
	}
	accessURL := strings.TrimSpace(string(body))
	if _, err := sfValidateHTTPSURL(accessURL, "SimpleFIN access URL"); err != nil {
		return "", err
	}
	return accessURL, nil
}

func sfInferAccountType(name, orgName string, balance float64, hasHoldings bool) (string, bool) {
	nameL := strings.ToLower(strings.TrimSpace(name))
	orgL := strings.ToLower(strings.TrimSpace(orgName))
	combined := strings.TrimSpace(orgL + " " + nameL)

	creditCardTokens := []string{
		"credit card", "credit crd", "visa", "mastercard", "amex", "american express",
		"discover", "sapphire", "freedom", "slate", "venture", "quicksilver", "savor",
		"active cash", "autograph", "double cash", "reflect card", "wf-cc", "wf cc",
		"prime card", "rewards card",
	}
	if containsAny(combined, creditCardTokens) || reCCToken.MatchString(nameL) {
		return "credit_card", false
	}

	mortgageTokens := []string{
		"mortgage", "pennymac", "home loan", "rocket mortgage",
		"mr. cooper", "freedom mortgage", "fha loan", "va loan",
	}
	if containsAny(combined, mortgageTokens) {
		return "mortgage", false
	}

	retirementTokens := []string{
		"401k", "401(k)", "403b", "403(b)", "457", "ira", "roth",
		"pension", "tsp", "retirement", "retire",
	}
	if containsAny(combined, retirementTokens) {
		return "retirement", true
	}

	loanTokens := []string{
		"student loan", "auto loan", "car loan", "personal loan",
		"aidvantage", "mohela", "nelnet", "navient", "heloc",
		"line of credit", "installment", "loan",
	}
	if containsAny(combined, loanTokens) {
		return "loan", false
	}

	savingsTokens := []string{
		"savings", "saving", "way2save", "money market", "high yield",
		"hysa", "vault", "360 performance", "certificate of deposit", "hsa",
	}
	if containsAny(combined, savingsTokens) || reCDToken.MatchString(nameL) {
		return "savings", true
	}

	checkingTokens := []string{
		"checking", "everyday", "clear access", "cash management",
		"360 checking", "total checking", "spend account", "wf-j", "wf-e", "wf-s",
	}
	if containsAny(combined, checkingTokens) {
		return "checking", true
	}

	investmentTokens := []string{
		"529", "brokerage", "investment", "invest", "individual", "tod", "taxable",
		"espp", "rsu", "fidelity", "vanguard", "schwab", "etrade", "e*trade",
		"robinhood", "wealthfront", "betterment",
	}
	if hasHoldings || containsAny(combined, investmentTokens) {
		return "investment", true
	}

	if strings.Contains(orgL, "sofi") {
		if balance < 0 {
			return "loan", false
		}
		return "checking", true
	}
	if strings.Contains(orgL, "capital one") || strings.Contains(orgL, "chase") {
		if balance < 0 {
			return "credit_card", false
		}
		return "checking", true
	}
	if strings.Contains(orgL, "wells fargo") || strings.HasPrefix(nameL, "wf") {
		if balance < 0 {
			return "credit_card", false
		}
		return "checking", true
	}

	if strings.Contains(nameL, "cash") || strings.Contains(nameL, "wallet") {
		return "cash", true
	}
	if balance < 0 {
		return "credit_card", false
	}
	return "other", true
}

func sfEpochToDate(raw any, fallback *time.Time) *time.Time {
	if raw == nil {
		return fallback
	}
	var ts int64
	switch v := raw.(type) {
	case float64:
		ts = int64(v)
	case int64:
		ts = v
	case int:
		ts = int64(v)
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return fallback
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fallback
		}
		ts = n
	default:
		return fallback
	}
	if ts <= 0 {
		return fallback
	}
	t := time.Unix(ts, 0).UTC()
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return &d
}

func sfExtractMerchant(tx map[string]any) (string, string) {
	payee := strings.TrimSpace(toString(tx["payee"]))
	description := strings.TrimSpace(toString(tx["description"]))
	memo := strings.TrimSpace(toString(tx["memo"]))

	merchant := payee
	if merchant == "" {
		merchant = description
	}
	if merchant == "" {
		merchant = memo
	}
	fullDesc := description
	if fullDesc == "" {
		fullDesc = memo
	}
	if fullDesc == "" {
		fullDesc = payee
	}
	if memo != "" && !strings.Contains(strings.ToLower(fullDesc), strings.ToLower(memo)) {
		if fullDesc != "" {
			fullDesc = fullDesc + " — " + memo
		} else {
			fullDesc = memo
		}
	}
	return truncateStr(merchant, 255), truncateStr(fullDesc, 500)
}

func sfMakeAccountCode(orgName, accountName, externalID string) string {
	orgSlug := strings.ToUpper(truncateStr(reNonAlnum.ReplaceAllString(orgName, ""), 6))
	if orgSlug == "" {
		orgSlug = "SF"
	}
	acctSlug := strings.ToUpper(truncateStr(reNonAlnum.ReplaceAllString(accountName, ""), 8))
	if acctSlug == "" {
		acctSlug = "ACCT"
	}
	sum := sha256.Sum256([]byte(externalID))
	suffix := strings.ToUpper(hex.EncodeToString(sum[:])[:4])
	return fmt.Sprintf("%s-%s-%s", orgSlug, acctSlug, suffix)
}

func (d *Domain) sfFetchAccounts(ctx context.Context, accessURL string, startDate, endDate time.Time, pending bool) (*sfFetchResult, error) {
	u, err := sfValidateHTTPSURL(accessURL, "SimpleFIN access URL")
	if err != nil {
		return nil, err
	}
	var username, password string
	if u.User != nil {
		username = u.User.Username()
		password, _ = u.User.Password()
	}

	acctURL := &url.URL{
		Scheme: u.Scheme,
		Host:   u.Host,
		Path:   strings.TrimRight(u.Path, "/") + "/accounts",
	}
	q := acctURL.Query()
	if !startDate.IsZero() {
		startDT := time.Date(startDate.Year(), startDate.Month(), startDate.Day(), 0, 0, 0, 0, time.UTC)
		q.Set("start-date", strconv.FormatInt(startDT.Unix(), 10))
	}
	if !endDate.IsZero() {
		endDT := time.Date(endDate.Year(), endDate.Month(), endDate.Day(), 23, 59, 59, 0, time.UTC)
		q.Set("end-date", strconv.FormatInt(endDT.Unix(), 10))
	}
	if pending {
		q.Set("pending", "1")
	}
	acctURL.RawQuery = q.Encode()

	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, acctURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("SimpleFIN request build failed: %w", err)
	}
	if username != "" || password != "" {
		req.SetBasicAuth(username, password)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("SimpleFIN network request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusForbidden {
		return nil, errors.New("SimpleFIN access denied (403): credentials revoked or invalid.")
	}
	if resp.StatusCode == http.StatusPaymentRequired {
		return nil, errors.New("SimpleFIN payment required (402).")
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("SimpleFIN /accounts returned HTTP %d.", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("SimpleFIN response read failed: %w", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("SimpleFIN returned invalid JSON.")
	}

	res := &sfFetchResult{}
	if errs, ok := payload["errors"].([]any); ok {
		for _, e := range errs {
			res.Errors = append(res.Errors, toString(e))
		}
	}

	instMap := make(map[string]sfInstitution)
	today := dateOnlyUTC(time.Now().UTC())

	rawAccts, _ := payload["accounts"].([]any)
	for _, item := range rawAccts {
		rawAcct, ok := item.(map[string]any)
		if !ok {
			continue
		}
		org, _ := rawAcct["org"].(map[string]any)
		orgDomain := strings.TrimSpace(toString(org["domain"]))
		orgName := strings.TrimSpace(toString(org["name"]))
		if orgName == "" {
			orgName = orgDomain
		}
		if orgName == "" {
			orgName = "Unknown Institution"
		}
		orgExtID := firstNonEmpty(
			strings.TrimSpace(toString(org["id"])),
			strings.TrimSpace(toString(org["sfin-url"])),
			orgDomain,
			orgName,
		)
		if _, exists := instMap[orgExtID]; !exists {
			instMap[orgExtID] = sfInstitution{
				ExternalOrgID: orgExtID,
				Name:          orgName,
				Domain:        orgDomain,
			}
		}

		acctExtID := strings.TrimSpace(toString(rawAcct["id"]))
		if acctExtID == "" {
			continue
		}
		acctName := strings.TrimSpace(toString(rawAcct["name"]))
		if acctName == "" {
			acctName = "Account"
		}
		currency := strings.ToUpper(truncateStr(strings.TrimSpace(toString(rawAcct["currency"])), 3))
		if currency == "" {
			currency = "USD"
		}
		balance := round2(toFloat(rawAcct["balance"]))
		var availBal *float64
		if rawAvail, ok := rawAcct["available-balance"]; ok && rawAvail != nil && strings.TrimSpace(toString(rawAvail)) != "" {
			v := round2(toFloat(rawAvail))
			availBal = &v
		}
		balDatePtr := sfEpochToDate(rawAcct["balance-date"], &today)
		balDate := today
		if balDatePtr != nil {
			balDate = *balDatePtr
		}

		rawHoldings, _ := rawAcct["holdings"].([]any)
		acctHoldingsCount := 0
		for _, rh := range rawHoldings {
			hm, ok := rh.(map[string]any)
			if !ok {
				continue
			}
			symbol := strings.ToUpper(strings.TrimSpace(firstNonEmpty(toString(hm["symbol"]), toString(hm["id"]), "UNKNOWN")))
			var hExtID *string
			if s := strings.TrimSpace(toString(hm["id"])); s != "" {
				hExtID = &s
			}
			var costBasis *float64
			if cb, ok := hm["cost_basis"]; ok && cb != nil && strings.TrimSpace(toString(cb)) != "" {
				v := round2(toFloat(cb))
				costBasis = &v
			}
			asOfPtr := sfEpochToDate(hm["created"], &balDate)
			asOf := balDate
			if asOfPtr != nil {
				asOf = *asOfPtr
			}
			res.Holdings = append(res.Holdings, sfHolding{
				AccountExternalID: acctExtID,
				ExternalID:        hExtID,
				Symbol:            symbol,
				Description:       strings.TrimSpace(toString(hm["description"])),
				Shares:            toFloat(hm["shares"]),
				CostBasis:         costBasis,
				MarketValue:       round2(toFloat(hm["market_value"])),
				AsOfDate:          asOf,
			})
			acctHoldingsCount++
		}

		acctType, isAsset := sfInferAccountType(acctName, orgName, balance, acctHoldingsCount > 0)
		res.Accounts = append(res.Accounts, sfAccount{
			ExternalID:            acctExtID,
			InstitutionExternalID: orgExtID,
			InstitutionName:       orgName,
			Name:                  acctName,
			Currency:              currency,
			Balance:               balance,
			AvailableBalance:      availBal,
			BalanceDate:           balDate,
			AccountType:           acctType,
			IsAsset:               isAsset,
		})

		rawTxs, _ := rawAcct["transactions"].([]any)
		for _, rt := range rawTxs {
			tm, ok := rt.(map[string]any)
			if !ok {
				continue
			}
			txExtID := strings.TrimSpace(toString(tm["id"]))
			amount := round2(toFloat(tm["amount"]))
			isPending := toBool(tm["pending"])
			transactedDate := sfEpochToDate(tm["transacted_at"], nil)
			fallbackDate := today
			if transactedDate != nil {
				fallbackDate = *transactedDate
			}
			postedPtr := sfEpochToDate(tm["posted"], &fallbackDate)
			postedDate := fallbackDate
			if postedPtr != nil {
				postedDate = *postedPtr
			}
			merchantName, description := sfExtractMerchant(tm)
			if txExtID == "" {
				h := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%.2f|%s", acctExtID, postedDate.Format("2006-01-02"), amount, description)))
				txExtID = "sf:" + hex.EncodeToString(h[:])[:24]
			}
			res.Transactions = append(res.Transactions, sfTransaction{
				AccountExternalID: acctExtID,
				ExternalID:        txExtID,
				PostedDate:        postedDate,
				TransactedDate:    transactedDate,
				Amount:            amount,
				MerchantName:      merchantName,
				Description:       description,
				IsPending:         isPending,
				RawPayload:        tm,
			})
		}
	}

	for _, inst := range instMap {
		res.Institutions = append(res.Institutions, inst)
	}
	return res, nil
}

func (d *Domain) resolveAndMirrorSimpleFINURL(ctx context.Context) string {
	if v, ok := d.getKVSetting(ctx, "simplefin_access_url"); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	envURL := strings.TrimSpace(os.Getenv("SIMPLEFIN_ACCESS_URL"))
	if envURL != "" && d.secretKey != "" {
		if enc, err := EncryptSecret(envURL, d.secretKey); err == nil {
			_, _ = d.db.Exec(ctx, `
				INSERT INTO ops.kv_settings (key, value_encrypted, is_secret, updated_at)
				VALUES ('simplefin_access_url', $1, TRUE, NOW())
				ON CONFLICT (key) DO NOTHING
			`, enc)
		}
	}
	return envURL
}

func (d *Domain) runSimpleFINSync(ctx context.Context) (map[string]any, error) {
	return d.runSimpleFINSyncWithLookback(ctx, 42)
}

func (d *Domain) runSimpleFINSyncWithLookback(ctx context.Context, lookbackDays int) (map[string]any, error) {
	accessURL := d.resolveAndMirrorSimpleFINURL(ctx)
	if accessURL == "" {
		return map[string]any{"skipped": true, "reason": "SimpleFIN not configured"}, nil
	}
	return d.syncSimpleFINToDB(ctx, accessURL, lookbackDays)
}

func (d *Domain) syncSimpleFINToDB(ctx context.Context, accessURL string, lookbackDays int) (map[string]any, error) {
	var syncRunID int64
	if err := d.db.QueryRow(ctx, `
		INSERT INTO ops.sync_runs (provider, status)
		VALUES ('simplefin', 'running')
		RETURNING id
	`).Scan(&syncRunID); err != nil {
		return nil, fmt.Errorf("create sync_runs row: %w", err)
	}

	failRun := func(err error) (map[string]any, error) {
		_, _ = d.db.Exec(ctx, `
			UPDATE ops.sync_runs
			SET status = 'failed',
				error_message = $1,
				finished_at = NOW()
			WHERE id = $2
		`, truncateStr(err.Error(), 1000), syncRunID)
		return nil, err
	}

	if lookbackDays < 1 {
		lookbackDays = 60
	}
	today := dateOnlyUTC(time.Now().UTC())
	startDate := today.AddDate(0, 0, -lookbackDays)

	data, err := d.sfFetchAccounts(ctx, accessURL, startDate, today, true)
	if err != nil {
		return failRun(err)
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		return failRun(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	instIDByExt := make(map[string]int64, len(data.Institutions))
	acctIDByExt := make(map[string]int64, len(data.Accounts))
	txAdded := 0
	txUpdated := 0
	holdingsSynced := 0
	accountsHiddenSkipped := 0

	for _, inst := range data.Institutions {
		var instID int64
		err := tx.QueryRow(ctx, `
			SELECT id FROM fin.institutions
			WHERE external_org_id = $1 OR LOWER(name) = LOWER($2)
			LIMIT 1
		`, inst.ExternalOrgID, inst.Name).Scan(&instID)
		if err == nil {
			_, err = tx.Exec(ctx, `
				UPDATE fin.institutions
				SET domain = COALESCE(NULLIF($1, ''), domain),
					provider = 'simplefin',
					external_org_id = COALESCE(external_org_id, $2),
					updated_at = NOW()
				WHERE id = $3
			`, inst.Domain, inst.ExternalOrgID, instID)
			if err != nil {
				return failRun(err)
			}
		} else if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `
				INSERT INTO fin.institutions (name, domain, provider, external_org_id)
				VALUES ($1, $2, 'simplefin', $3)
				RETURNING id
			`, inst.Name, inst.Domain, inst.ExternalOrgID).Scan(&instID)
			if err != nil {
				return failRun(err)
			}
		} else {
			return failRun(err)
		}
		instIDByExt[inst.ExternalOrgID] = instID
	}

	for _, acct := range data.Accounts {
		var instIDPtr *int64
		if id, ok := instIDByExt[acct.InstitutionExternalID]; ok {
			instIDPtr = &id
		}

		var existingID int64
		var isActive, autoAmortize bool
		err := tx.QueryRow(ctx, `
			SELECT a.id, a.is_active, COALESCE(dp.auto_amortize, FALSE) AS auto_amortize
			FROM fin.accounts a
			LEFT JOIN fin.debt_profiles dp ON dp.account_id = a.id
			WHERE a.external_id = $1
			LIMIT 1
		`, acct.ExternalID).Scan(&existingID, &isActive, &autoAmortize)

		var acctID int64
		if err == nil {
			// Skip hidden (is_active=FALSE) and auto_amortize=TRUE debt accounts (e.g. PennyMac Mortgage)
			// so SimpleFIN never overwrites their balances, snapshots, holdings, or transactions.
			if !isActive || autoAmortize {
				accountsHiddenSkipped++
				continue
			}
			acctID = existingID
			// Preserve user-customized display name (fin.accounts.name) and hidden/active flags.
			_, err = tx.Exec(ctx, `
				UPDATE fin.accounts
				SET institution_id = COALESCE($1, institution_id),
					currency = $2,
					current_balance = $3,
					available_balance = $4,
					last_synced_at = NOW(),
					updated_at = NOW()
				WHERE id = $5
			`, instIDPtr, acct.Currency, acct.Balance, acct.AvailableBalance, acctID)
			if err != nil {
				return failRun(err)
			}
		} else if errors.Is(err, pgx.ErrNoRows) {
			cleanName := strings.TrimSpace(reBadNameChars.ReplaceAllString(acct.Name, ""))
			cleanName = strings.TrimSpace(reMultiSpace.ReplaceAllString(cleanName, " "))
			if cleanName == "" {
				cleanName = acct.Name
			}
			code := sfMakeAccountCode(acct.InstitutionName, cleanName, acct.ExternalID)
			err = tx.QueryRow(ctx, `
				INSERT INTO fin.accounts (
					institution_id, external_id, code, name, account_type,
					currency, current_balance, available_balance, is_asset,
					last_synced_at
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NOW())
				RETURNING id
			`, instIDPtr, acct.ExternalID, code, cleanName, acct.AccountType,
				acct.Currency, acct.Balance, acct.AvailableBalance, acct.IsAsset).Scan(&acctID)
			if err != nil {
				return failRun(err)
			}
		} else {
			return failRun(err)
		}

		acctIDByExt[acct.ExternalID] = acctID

		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.account_balance_snapshots (
				account_id, snapshot_date, balance, available_balance, source
			)
			VALUES ($1, $2, $3, $4, 'simplefin')
			ON CONFLICT (account_id, snapshot_date) DO UPDATE
			SET balance = EXCLUDED.balance,
				available_balance = EXCLUDED.available_balance,
				source = EXCLUDED.source
		`, acctID, acct.BalanceDate, acct.Balance, acct.AvailableBalance); err != nil {
			return failRun(err)
		}

		// Record SimpleFIN source snapshot for unified Account Data Explorer
		sfCur := acct.Balance
		_ = upsertAccountSourceSnapshot(ctx, tx, AccountSourceSnapshotInput{
			AccountID:              acctID,
			Source:                 "simplefin",
			ExternalAccountID:      acct.ExternalID,
			InstitutionName:        acct.InstitutionName,
			AccountName:            acct.Name,
			BalanceCurrent:         &sfCur,
			BalanceAvailable:       acct.AvailableBalance,
			BalanceIncludesPending: false,
			RawPayload:             acct,
		})
	}

	for _, h := range data.Holdings {
		acctID, ok := acctIDByExt[h.AccountExternalID]
		if !ok {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.holdings (
				account_id, external_id, symbol, description, shares,
				cost_basis, market_value, as_of_date
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (account_id, symbol) DO UPDATE
			SET external_id = COALESCE(EXCLUDED.external_id, fin.holdings.external_id),
				description = EXCLUDED.description,
				shares = EXCLUDED.shares,
				cost_basis = EXCLUDED.cost_basis,
				market_value = EXCLUDED.market_value,
				as_of_date = EXCLUDED.as_of_date,
				updated_at = NOW()
		`, acctID, h.ExternalID, h.Symbol, h.Description, h.Shares, h.CostBasis, h.MarketValue, h.AsOfDate); err != nil {
			return failRun(err)
		}
		holdingsSynced++
	}

	var syncedTxIDs []int64
	for _, t := range data.Transactions {
		acctID, ok := acctIDByExt[t.AccountExternalID]
		if !ok {
			continue
		}
		rawBytes, _ := json.Marshal(t.RawPayload)
		var ledgerTxID int64
		var wasInserted bool
		if err := tx.QueryRow(ctx, `
			INSERT INTO fin.transactions (
				account_id, external_id, posted_date, transacted_date,
				amount, merchant_name, description, is_pending,
				source, raw_payload
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'simplefin', $9::jsonb)
			ON CONFLICT (account_id, external_id) DO UPDATE
			SET posted_date = EXCLUDED.posted_date,
				transacted_date = COALESCE(EXCLUDED.transacted_date, fin.transactions.transacted_date),
				amount = EXCLUDED.amount,
				merchant_name = CASE
					WHEN fin.transactions.merchant_name = '' THEN EXCLUDED.merchant_name
					ELSE fin.transactions.merchant_name
				END,
				description = EXCLUDED.description,
				is_pending = EXCLUDED.is_pending,
				raw_payload = EXCLUDED.raw_payload,
				updated_at = NOW()
			RETURNING id, (xmax = 0) AS was_inserted
		`, acctID, t.ExternalID, t.PostedDate, t.TransactedDate, t.Amount,
			t.MerchantName, t.Description, t.IsPending, string(rawBytes)).Scan(&ledgerTxID, &wasInserted); err != nil {
			return failRun(err)
		}
		var matchedPtr *int64
		if ledgerTxID > 0 {
			matchedPtr = &ledgerTxID
			syncedTxIDs = append(syncedTxIDs, ledgerTxID)
		}
		_ = upsertAccountSourceTransaction(ctx, tx, AccountSourceTxInput{
			AccountID:            acctID,
			Source:               "simplefin",
			ExternalTxID:         t.ExternalID,
			PostedDate:           t.PostedDate.Format("2006-01-02"),
			Amount:               t.Amount,
			Description:          t.Description,
			MerchantName:         t.MerchantName,
			Pending:              t.IsPending,
			MatchedTransactionID: matchedPtr,
			RawPayload:           t.RawPayload,
		})
		if wasInserted {
			txAdded++
		} else {
			txUpdated++
		}
	}

	// Recompute SimpleFIN source snapshot pending_total for every synced account
	for _, acctID := range acctIDByExt {
		refreshSourceSnapshotPendingTotal(ctx, tx, acctID, "simplefin")
	}

	// Auto-archive SimpleFIN accounts that are completely absent from a clean, zero-error sync.
	// Guard: NEVER auto-archive if SimpleFIN returned any error or zero accounts!
	accountsArchived := 0
	if len(data.Errors) == 0 && len(data.Accounts) > 0 {
		returnedExtIDs := make([]string, 0, len(data.Accounts))
		for _, a := range data.Accounts {
			if id := strings.TrimSpace(a.ExternalID); id != "" {
				returnedExtIDs = append(returnedExtIDs, id)
			}
		}
		if len(returnedExtIDs) > 0 {
			archivedRows, aErr := tx.Query(ctx, `
				UPDATE fin.accounts a
				SET is_archived = TRUE,
				    is_active = FALSE,
				    updated_at = NOW()
				FROM fin.institutions i
				WHERE a.institution_id = i.id
				  AND i.provider = 'simplefin'
				  AND a.external_id IS NOT NULL
				  AND TRIM(a.external_id) <> ''
				  AND a.is_active = TRUE
				  AND COALESCE(a.is_archived, FALSE) = FALSE
				  AND NOT (a.external_id = ANY($1))
				  AND NOT EXISTS (
				      SELECT 1 FROM fin.debt_profiles dp
				      WHERE dp.account_id = a.id AND dp.auto_amortize = TRUE
				  )
				RETURNING a.id, a.name, a.external_id
			`, returnedExtIDs)
			if aErr == nil {
				for archivedRows.Next() {
					var aid int64
					var aname, aext string
					if archivedRows.Scan(&aid, &aname, &aext) == nil {
						accountsArchived++
						slog.Info("auto-archived SimpleFIN account absent from clean sync",
							"account_id", aid, "account_name", aname, "external_id", aext)
					}
				}
				archivedRows.Close()
			}
		}
	}

	errorSummary := truncateStr(strings.Join(data.Errors, "; "), 1000)
	if _, err := tx.Exec(ctx, `
		UPDATE ops.sync_runs
		SET status = 'succeeded',
			accounts_synced = $1,
			transactions_added = $2,
			transactions_updated = $3,
			error_message = $4,
			finished_at = NOW()
		WHERE id = $5
	`, len(acctIDByExt), txAdded, txUpdated, errorSummary, syncRunID); err != nil {
		return failRun(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return failRun(err)
	}

	if len(syncedTxIDs) > 0 {
		d.EvaluateTransactionFlows(ctx, nil, syncedTxIDs)
	}

	return map[string]any{
		"sync_run_id":             syncRunID,
		"status":                  "succeeded",
		"accounts_synced":         len(acctIDByExt),
		"accounts_hidden_skipped": accountsHiddenSkipped,
		"accounts_archived":       accountsArchived,
		"transactions_added":      txAdded,
		"transactions_updated":    txUpdated,
		"holdings_synced":         holdingsSynced,
		"errors":                  data.Errors,
	}, nil
}

// SimpleFINTrackedAccount represents an active SimpleFIN-linked account evaluated for archival.
type SimpleFINTrackedAccount struct {
	ID           int64
	Name         string
	ExternalID   string
	IsActive     bool
	IsArchived   bool
	AutoAmortize bool
}

// FindSimpleFINAccountsToArchive returns IDs of active SimpleFIN-linked accounts absent from
// a clean, zero-error SimpleFIN sync. Returns nil if syncErrors is non-empty or returnedExtIDs is empty.
func FindSimpleFINAccountsToArchive(
	existing []SimpleFINTrackedAccount,
	returnedExtIDs []string,
	syncErrors []string,
) []int64 {
	if len(syncErrors) > 0 || len(returnedExtIDs) == 0 {
		return nil
	}
	present := make(map[string]bool, len(returnedExtIDs))
	for _, id := range returnedExtIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			present[trimmed] = true
		}
	}
	if len(present) == 0 {
		return nil
	}
	var toArchive []int64
	for _, a := range existing {
		ext := strings.TrimSpace(a.ExternalID)
		if ext == "" || !a.IsActive || a.IsArchived || a.AutoAmortize {
			continue
		}
		if !present[ext] {
			toArchive = append(toArchive, a.ID)
		}
	}
	return toArchive
}

// ============================================================================
// Reconciler: Rules, Transfers, Recurring Bills, PITI Auto-Amortize, Receipts
// ============================================================================

type fallbackHeuristic struct {
	categoryName string
	markTransfer bool
	positiveOnly bool
	keywords     []string
}

var reconcilerFallbackHeuristics = []fallbackHeuristic{
	{
		categoryName: "Credit Card Payment / Transfer",
		markTransfer: true,
		keywords: []string{
			"payment thank you", "autopay payment", "credit card payment", "credit crd",
			"chase credit crd", "capital one mobile pmt", "capital one online pmt",
			"wf credit card auto pay", "online banking transfer", "transfer to ",
			"transfer from ", "autopay transfer", "citi autopay",
		},
	},
	{
		categoryName: "Vehicle Fuel & Gas",
		keywords: []string{
			"costco gas", "shell oil", "chevron", "exxon", "mobil", "maverik", "sinclair",
			"arco ", "valero", "circle k", "pilot travel", "love's", "gas station", "fuel center",
		},
	},
	{
		categoryName: "Mortgage & Housing",
		keywords: []string{
			"pennymac", "mortgage", "mr. cooper", "rocket mortgage",
			"homeowners assoc", "hoa dues", "property tax",
		},
	},
	{
		categoryName: "Internet & Mobile",
		keywords: []string{
			"sparklight", "t-mobile", "tmobile", "us mobile", "verizon wireless",
			"at&t", "comcast", "xfinity", "starlink", "google fi",
		},
	},
	{
		categoryName: "Utilities (Electric/Gas/Water/Trash)",
		keywords: []string{
			"idaho power", "intermountain gas", "duke energy", "electric", "natural gas",
			"water utility", "city water", "sewer", "waste management", "republic services",
			"trash service", "power company",
		},
	},
	{
		categoryName: "Student Loans & Debt",
		keywords:     []string{"sofi", "aidvantage", "mohela", "nelnet", "navient", "dept of ed", "student loan"},
	},
	{
		categoryName: "Food & Groceries",
		keywords: []string{
			"costco", "walmart", "kroger", "albertsons", "safeway", "winco", "trader joe",
			"whole foods", "aldi", "publix", "sprouts", "fred meyer", "smiths food",
			"meijer", "grocery", "supermarket",
		},
	},
	{
		categoryName: "Dining & Going Out",
		keywords: []string{
			"starbucks", "mcdonald", "chick-fil-a", "chipotle", "panera", "wendy's",
			"taco bell", "subway", "doordash", "uber eats", "grubhub", "pizza",
			"coffee", "cafe", "restaurant", "brewery", "bakery",
		},
	},
	{
		categoryName: "Subscriptions & Streaming",
		keywords: []string{
			"netflix", "spotify", "hulu", "disney+", "disney plus", "youtube", "apple.com/bill",
			"amazon prime", "audible", "icloud", "google one", "openai", "chatgpt",
			"claude.ai", "anthropic", "peacock", "paramount+", "max.com",
		},
	},
	{
		categoryName: "Health, Fitness & Insurance",
		keywords: []string{
			"cvs/pharmacy", "walgreens", "pharmacy", "dental", "clinic", "hospital",
			"ymca", "fitness", "geico", "state farm", "progressive", "allstate",
			"usaa", "insurance", "blue cross", "cigna", "aetna",
		},
	},
	{
		categoryName: "Auto Payment & Maintenance",
		keywords: []string{
			"auto loan", "toyota financial", "honda financial", "ally auto", "ford credit",
			"jiffy lube", "discount tire", "les schwab", "autozone", "o'reilly auto", "car wash", "dmv",
		},
	},
	{
		categoryName: "Childcare & Family",
		keywords:     []string{"daycare", "preschool", "childcare", "pediatric", "tuition"},
	},
	{
		categoryName: "529 & Investing",
		keywords:     []string{"529 plan", "fidelity", "vanguard", "schwab", "wealthfront", "betterment"},
	},
	{
		categoryName: "Paycheck / Salary",
		positiveOnly: true,
		keywords:     []string{"payroll", "direct dep", "salary", "paycheck", "adp ", "workday", "gusto"},
	},
	{
		categoryName: "Shopping & Household",
		keywords:     []string{"amazon", "amzn", "target", "home depot", "lowe's", "lowes", "ikea", "best buy", "etsy"},
	},
	{
		categoryName: "Travel & Recreation",
		keywords: []string{
			"delta air", "united air", "southwest air", "american air",
			"airbnb", "marriott", "hilton", "hyatt", "hotel", "expedia",
		},
	},
}

func recPatternMatches(pattern, text string) bool {
	pat := strings.TrimSpace(pattern)
	if pat == "" || text == "" {
		return false
	}
	explicitRegex := false
	lowerPat := strings.ToLower(pat)
	if strings.HasPrefix(lowerPat, "regex:") {
		pat = strings.TrimSpace(pat[6:])
		explicitRegex = true
	} else if strings.HasPrefix(lowerPat, "re:") {
		pat = strings.TrimSpace(pat[3:])
		explicitRegex = true
	}
	if explicitRegex || reRegexHint.MatchString(pat) {
		rx, err := regexp.Compile("(?i)" + pat)
		if err == nil {
			return rx.MatchString(text)
		}
		return strings.Contains(strings.ToLower(text), strings.ToLower(pat))
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(pat))
}

func recNormalizeMerchant(name string) string {
	s := strings.ToLower(name)
	s = reStoreNum.ReplaceAllString(s, " ")
	s = reMerchantNoise.ReplaceAllString(s, " ")
	s = reMerchantNonAln.ReplaceAllString(s, " ")
	return strings.TrimSpace(reMultiWS.ReplaceAllString(s, " "))
}

// sequenceMatcherRatio mirrors Python's difflib.SequenceMatcher(None, a, b).ratio().
func sequenceMatcherRatio(a, b string) float64 {
	ra := []rune(a)
	rb := []rune(b)
	total := len(ra) + len(rb)
	if total == 0 {
		return 1.0
	}
	matched := countMatchingRunes(ra, rb)
	return (2.0 * float64(matched)) / float64(total)
}

func countMatchingRunes(a, b []rune) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	bestI, bestJ, bestLen := 0, 0, 0
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for i := 0; i < len(a); i++ {
		for j := 0; j < len(b); j++ {
			if a[i] == b[j] {
				v := prev[j] + 1
				curr[j+1] = v
				if v > bestLen {
					bestLen = v
					bestI = i - v + 1
					bestJ = j - v + 1
				}
			} else {
				curr[j+1] = 0
			}
		}
		prev, curr = curr, prev
		for k := range curr {
			curr[k] = 0
		}
	}
	if bestLen == 0 {
		return 0
	}
	return bestLen + countMatchingRunes(a[:bestI], b[:bestJ]) + countMatchingRunes(a[bestI+bestLen:], b[bestJ+bestLen:])
}

func recMerchantSimilarity(a, b string) float64 {
	na := recNormalizeMerchant(a)
	nb := recNormalizeMerchant(b)
	if na == "" || nb == "" {
		return 0.0
	}
	if na == nb {
		return 1.0
	}
	if strings.Contains(nb, na) || strings.Contains(na, nb) {
		shorter := len(na)
		if len(nb) < shorter {
			shorter = len(nb)
		}
		if shorter >= 4 {
			return 0.90
		}
	}
	toksA := make(map[string]bool)
	for _, t := range strings.Fields(na) {
		if len(t) >= 2 {
			toksA[t] = true
		}
	}
	toksB := make(map[string]bool)
	for _, t := range strings.Fields(nb) {
		if len(t) >= 2 {
			toksB[t] = true
		}
	}
	tokenScore := 0.0
	if len(toksA) > 0 && len(toksB) > 0 {
		overlap := 0
		for t := range toksA {
			if toksB[t] {
				overlap++
			}
		}
		minLen := len(toksA)
		if len(toksB) < minLen {
			minLen = len(toksB)
		}
		tokenScore = float64(overlap) / float64(minLen)
	}
	seqScore := sequenceMatcherRatio(na, nb)
	if tokenScore*0.92 > seqScore {
		return tokenScore * 0.92
	}
	return seqScore
}

func (d *Domain) applyRulesToUncategorized(ctx context.Context) (int, error) {
	catRows, err := queryRowsMaps(ctx, d.db, `SELECT id, name FROM fin.categories WHERE is_active = TRUE`)
	if err != nil {
		return 0, err
	}
	catByName := make(map[string]int64, len(catRows))
	for _, r := range catRows {
		catByName[toString(r["name"])] = toInt64(r["id"])
	}
	var uncatArg any
	if uid, ok := catByName["Uncategorized"]; ok {
		uncatArg = uid
	}

	rules, err := queryRowsMaps(ctx, d.db, `
		SELECT id, name, match_pattern, match_field, category_id, set_merchant_name, mark_transfer
		FROM fin.categorization_rules
		WHERE is_active = TRUE
		ORDER BY priority ASC, id ASC
	`)
	if err != nil {
		return 0, err
	}

	txs, err := queryRowsMaps(ctx, d.db, `
		SELECT id, amount, merchant_name, description, category_id, is_transfer
		FROM fin.transactions
		WHERE category_id IS NULL OR ($1::bigint IS NOT NULL AND category_id = $1)
	`, uncatArg)
	if err != nil {
		return 0, err
	}

	updated := 0
	for _, tx := range txs {
		merchant := toString(tx["merchant_name"])
		desc := toString(tx["description"])
		combined := strings.TrimSpace(merchant + " " + desc)
		amount := toFloat(tx["amount"])
		origTransfer := toBool(tx["is_transfer"])

		var matchedCatID *int64
		var newMerchant *string
		markTransfer := origTransfer

		// 1. User-defined rules in priority order
		for _, rule := range rules {
			field := toString(rule["match_field"])
			haystack := combined
			if field == "merchant" {
				haystack = merchant
			} else if field == "description" {
				haystack = desc
			}
			if recPatternMatches(toString(rule["match_pattern"]), haystack) {
				cid := toInt64(rule["category_id"])
				matchedCatID = &cid
				if sm := strings.TrimSpace(toString(rule["set_merchant_name"])); sm != "" {
					newMerchant = &sm
				}
				if toBool(rule["mark_transfer"]) {
					markTransfer = true
				}
				break
			}
		}

		// 2. Built-in household heuristics fallback
		if matchedCatID == nil {
			lowCombined := strings.ToLower(combined)
			for _, h := range reconcilerFallbackHeuristics {
				if h.positiveOnly && amount <= 0 {
					continue
				}
				if containsAny(lowCombined, h.keywords) {
					if cid, ok := catByName[h.categoryName]; ok {
						cidCopy := cid
						matchedCatID = &cidCopy
						if h.markTransfer {
							markTransfer = true
						}
						break
					}
				}
			}
		}

		if matchedCatID == nil {
			continue
		}

		var origCatID *int64
		if tx["category_id"] != nil {
			v := toInt64(tx["category_id"])
			origCatID = &v
		}
		catChanged := origCatID == nil || *origCatID != *matchedCatID
		merchChanged := newMerchant != nil && *newMerchant != merchant
		if !catChanged && !merchChanged && markTransfer == origTransfer {
			continue
		}

		if _, err := d.db.Exec(ctx, `
			UPDATE fin.transactions
			SET category_id = $1,
				merchant_name = COALESCE($2, merchant_name),
				is_transfer = $3,
				updated_at = NOW()
			WHERE id = $4
		`, *matchedCatID, newMerchant, markTransfer, toInt64(tx["id"])); err != nil {
			return updated, err
		}
		updated++
	}
	return updated, nil
}

func (d *Domain) detectAndPairTransfers(ctx context.Context, daysWindow int) (int, error) {
	if daysWindow < 0 {
		daysWindow = 0
	}
	var xferCatID *int64
	if row, err := queryRowMap(ctx, d.db, `SELECT id FROM fin.categories WHERE name = 'Credit Card Payment / Transfer' LIMIT 1`); err == nil {
		id := toInt64(row["id"])
		xferCatID = &id
	}
	var uncatID *int64
	if row, err := queryRowMap(ctx, d.db, `SELECT id FROM fin.categories WHERE name = 'Uncategorized' LIMIT 1`); err == nil {
		id := toInt64(row["id"])
		uncatID = &id
	}

	candidates, err := queryRowsMaps(ctx, d.db, `
		SELECT t.id, t.account_id, t.posted_date, t.amount, t.merchant_name,
		       t.description, t.category_id, a.account_type
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		WHERE a.is_active = TRUE
		  AND t.transfer_pair_id IS NULL
		  AND t.amount <> 0
		ORDER BY t.posted_date ASC, t.id ASC
	`)
	if err != nil {
		return 0, err
	}

	type txCand struct {
		id         int64
		accountID  int64
		postedDate time.Time
		amount     float64
		merchant   string
		desc       string
		categoryID *int64
	}

	negByCents := make(map[int64][]txCand)
	posByCents := make(map[int64][]txCand)
	for _, r := range candidates {
		amt := round2(toFloat(r["amount"]))
		cents := int64(math.Round(math.Abs(amt) * 100))
		if cents == 0 {
			continue
		}
		var cid *int64
		if r["category_id"] != nil {
			v := toInt64(r["category_id"])
			cid = &v
		}
		c := txCand{
			id:         toInt64(r["id"]),
			accountID:  toInt64(r["account_id"]),
			postedDate: parseDateOrToday(toString(r["posted_date"])),
			amount:     amt,
			merchant:   toString(r["merchant_name"]),
			desc:       toString(r["description"]),
			categoryID: cid,
		}
		if amt < 0 {
			negByCents[cents] = append(negByCents[cents], c)
		} else {
			posByCents[cents] = append(posByCents[cents], c)
		}
	}

	pairedIDs := make(map[int64]bool)
	xferKeywords := []string{"payment", "autopay", "transfer", "thank you", "credit crd", "pmt", "ach"}
	pairsLinked := 0

	for cents, negs := range negByCents {
		posList := posByCents[cents]
		if len(posList) == 0 {
			continue
		}
		for _, neg := range negs {
			if pairedIDs[neg.id] {
				continue
			}
			bestIdx := -1
			bestHint := 2
			bestDays := daysWindow + 1
			for i, pos := range posList {
				if pairedIDs[pos.id] || pos.accountID == neg.accountID {
					continue
				}
				dayDiff := absDays(pos.postedDate, neg.postedDate)
				if dayDiff > daysWindow {
					continue
				}
				text := strings.ToLower(neg.merchant + " " + neg.desc + " " + pos.merchant + " " + pos.desc)
				hint := 1
				if containsAny(text, xferKeywords) {
					hint = 0
				}
				if bestIdx == -1 || hint < bestHint || (hint == bestHint && dayDiff < bestDays) {
					bestIdx = i
					bestHint = hint
					bestDays = dayDiff
				}
			}
			if bestIdx == -1 {
				continue
			}
			pos := posList[bestIdx]
			pairedIDs[neg.id] = true
			pairedIDs[pos.id] = true

			pair := []struct {
				txID      int64
				partnerID int64
				catID     *int64
			}{
				{neg.id, pos.id, neg.categoryID},
				{pos.id, neg.id, pos.categoryID},
			}
			for _, p := range pair {
				newCat := p.catID
				if xferCatID != nil && (newCat == nil || (uncatID != nil && *newCat == *uncatID)) {
					newCat = xferCatID
				}
				if _, err := d.db.Exec(ctx, `
					UPDATE fin.transactions
					SET is_transfer = TRUE,
						transfer_pair_id = $1,
						category_id = $2,
						updated_at = NOW()
					WHERE id = $3
				`, p.partnerID, newCat, p.txID); err != nil {
					return pairsLinked, err
				}
			}
			pairsLinked++
		}
	}
	return pairsLinked, nil
}

func nextMonthFirst(monthStart time.Time) time.Time {
	return time.Date(monthStart.Year(), monthStart.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

func (d *Domain) autoMatchRecurringBills(ctx context.Context, budgetMonth time.Time) (map[string]any, error) {
	monthStart := time.Date(budgetMonth.Year(), budgetMonth.Month(), 1, 0, 0, 0, 0, time.UTC)
	monthEnd := nextMonthFirst(monthStart)
	windowStart := monthStart.AddDate(0, 0, -3)
	windowEnd := monthEnd.AddDate(0, 0, 3)

	var monthlyBudgetID *int64
	if mbRow, err := queryRowMap(ctx, d.db, `SELECT id FROM fin.monthly_budgets WHERE budget_month = $1 LIMIT 1`, monthStart); err == nil {
		id := toInt64(mbRow["id"])
		monthlyBudgetID = &id
	}

	// 1. Ensure occurrence rows exist for all active monthly/weekly/biweekly bills & auto-matched variable lines
	activeBills, err := queryRowsMaps(ctx, d.db, `
		SELECT id, name, expected_amount, due_day, account_id, match_pattern, is_variable,
		       cadence, amount_type, schedule_mode, schedule_weekdays, schedule_nth,
		       per_occurrence_amount, scale_five_weekends
		FROM fin.recurring_bills
		WHERE is_active = TRUE
		  AND cadence IN ('monthly', 'weekly', 'biweekly')
		  AND (item_kind = 'bill' OR (item_kind = 'variable_bucket' AND TRIM(COALESCE(match_pattern, '')) <> ''))
		ORDER BY sort_order ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}

	occurrencesEnsured := 0
	for _, bill := range activeBills {
		scaled := ComputeScaledMonthlyAmount(buildScheduleSpecFromMap(bill), monthStart)
		if _, err := d.db.Exec(ctx, `
			INSERT INTO fin.recurring_bill_occurrences (recurring_bill_id, budget_month, expected_amount)
			VALUES ($1, $2, $3)
			ON CONFLICT (recurring_bill_id, budget_month) DO NOTHING
		`, toInt64(bill["id"]), monthStart, scaled.MonthlyAmount); err != nil {
			return nil, err
		}
		occurrencesEnsured++
	}

	// 2. Load unmatched occurrences plus all multi-entry (weekly/biweekly/variable/group_all_matches) bills
	unmatchedOccs, err := queryRowsMaps(ctx, d.db, `
		SELECT o.id AS occ_id, o.recurring_bill_id, o.expected_amount,
		       o.matched_transaction_id AS occ_matched_tx_id,
		       o.is_paid AS occ_is_paid,
		       b.expected_amount AS bill_expected_amount,
		       b.name, b.due_day, b.account_id, b.match_pattern, b.is_variable,
		       b.item_kind, b.cadence, b.amount_type, b.schedule_mode, b.schedule_weekdays,
		       b.schedule_nth, b.per_occurrence_amount, b.match_min_amount, b.match_max_amount,
		       COALESCE(b.match_day_tolerance, 3) AS match_day_tolerance,
		       COALESCE(b.scale_five_weekends, FALSE) AS scale_five_weekends,
		       COALESCE(b.group_all_matches, FALSE) AS group_all_matches
		FROM fin.recurring_bill_occurrences o
		JOIN fin.recurring_bills b ON b.id = o.recurring_bill_id
		WHERE o.budget_month = $1
		  AND (
		      (o.matched_transaction_id IS NULL AND o.is_paid = FALSE)
		      OR COALESCE(b.group_all_matches, FALSE) = TRUE
		      OR b.cadence IN ('weekly', 'biweekly')
		      OR b.item_kind = 'variable_bucket'
		  )
		  AND b.is_active = TRUE
		  AND (b.item_kind = 'bill' OR (b.item_kind = 'variable_bucket' AND TRIM(COALESCE(b.match_pattern, '')) <> ''))
		ORDER BY b.sort_order ASC, b.id ASC
	`, monthStart)
	if err != nil {
		return nil, err
	}

	// 3. Load candidate unlinked outgoing cashflow non-reimbursement transactions
	txCandidates, err := queryRowsMaps(ctx, d.db, `
		SELECT t.id, t.account_id, t.posted_date, t.amount, t.merchant_name,
		       t.description, t.is_transfer
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
		  AND t.posted_date >= $1
		  AND t.posted_date < $2
		  AND t.amount < 0
		  AND t.is_reimbursement = FALSE
		  AND COALESCE(c.kind, '') <> 'reimbursement'
		  AND NOT EXISTS (
		      SELECT 1 FROM fin.recurring_bill_occurrences rbo
		      WHERE rbo.matched_transaction_id = t.id
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM fin.monthly_line_transactions mlt
		      WHERE mlt.transaction_id = t.id
		  )
		ORDER BY t.posted_date ASC, t.id ASC
	`, windowStart, windowEnd)
	if err != nil {
		return nil, err
	}

	usedTxIDs := make(map[int64]bool)
	matchedBills := make([]map[string]any, 0)
	billCreepAlerts := 0
	priceDriftUpdates := 0

	for _, occ := range unmatchedOccs {
		occID := toInt64(occ["occ_id"])
		billID := toInt64(occ["recurring_bill_id"])
		billName := toString(occ["name"])
		expected := math.Abs(round2(toFloat(occ["expected_amount"])))
		billExpected := math.Abs(round2(toFloat(occ["bill_expected_amount"])))
		isVariable := toBool(occ["is_variable"]) || toString(occ["amount_type"]) == "variable" || toString(occ["item_kind"]) == "variable_bucket"
		cadence := strings.ToLower(toString(occ["cadence"]))
		groupAll := toBool(occ["group_all_matches"]) || cadence == "weekly" || cadence == "biweekly" || toString(occ["item_kind"]) == "variable_bucket"
		matchPattern := strings.TrimSpace(toString(occ["match_pattern"]))
		var minAmt, maxAmt *float64
		if occ["match_min_amount"] != nil {
			v := round2(toFloat(occ["match_min_amount"]))
			minAmt = &v
		}
		if occ["match_max_amount"] != nil {
			v := round2(toFloat(occ["match_max_amount"]))
			maxAmt = &v
		}
		_, _, flowRules, _ := d.loadActiveBudgetFlow(ctx)
		defaultDayTol := flowRules.AutoMatchDayTolerance
		if defaultDayTol < 0 {
			defaultDayTol = 3
		}
		dayTol := int(toInt64(occ["match_day_tolerance"]))
		if occ["match_day_tolerance"] == nil || dayTol == 3 {
			dayTol = defaultDayTol
		}
		schedSpec := buildScheduleSpecFromMap(occ)
		schedRule := ScheduleMatchRule{
			Name:         billName,
			MatchPattern: matchPattern,
			MinAmount:    minAmt,
			MaxAmount:    maxAmt,
			DayTolerance: dayTol,
			Schedule:     schedSpec,
		}
		hasScheduleOrBounds := cadence == "weekly" || cadence == "biweekly" || schedSpec.ScheduleMode == "nth_weekday" || minAmt != nil || maxAmt != nil
		var billAccountID *int64
		if occ["account_id"] != nil {
			v := toInt64(occ["account_id"])
			billAccountID = &v
		}
		var occMatchedTxID *int64
		if occ["occ_matched_tx_id"] != nil {
			v := toInt64(occ["occ_matched_tx_id"])
			occMatchedTxID = &v
		}

		if groupAll {
			groupedTxs := make([]map[string]any, 0)
			for _, tx := range txCandidates {
				txID := toInt64(tx["id"])
				if usedTxIDs[txID] {
					continue
				}
				txDate := parseDateOrToday(toString(tx["posted_date"]))
				if toBool(tx["is_transfer"]) && matchPattern == "" {
					continue
				}
				if hasScheduleOrBounds && matchPattern != "" {
					cand := MatchTxCandidate{
						ID:           txID,
						PostedDate:   txDate,
						Amount:       toFloat(tx["amount"]),
						MerchantName: toString(tx["merchant_name"]),
						Description:  toString(tx["description"]),
						AccountID:    toInt64(tx["account_id"]),
						IsTransfer:   toBool(tx["is_transfer"]),
					}
					if !TransactionMatchesScheduleRule(cand, schedRule, monthStart) {
						continue
					}
				} else {
					if txDate.Before(monthStart) || !txDate.Before(monthEnd) {
						continue
					}
					txText := strings.TrimSpace(toString(tx["merchant_name"]) + " " + toString(tx["description"]))
					if matchPattern != "" {
						if !recPatternMatches(matchPattern, txText) {
							continue
						}
					} else {
						s1 := recMerchantSimilarity(billName, toString(tx["merchant_name"]))
						s2 := recMerchantSimilarity(billName, txText)
						if math.Max(s1, s2) < 0.75 {
							continue
						}
					}
				}
				groupedTxs = append(groupedTxs, tx)
			}
			if len(groupedTxs) == 0 {
				continue
			}
			for _, tx := range groupedTxs {
				usedTxIDs[toInt64(tx["id"])] = true
			}

			var lineID *int64
			if monthlyBudgetID != nil {
				if lRow, err := queryRowMap(ctx, d.db, `
					SELECT id, matched_transaction_id
					FROM fin.monthly_budget_lines
					WHERE monthly_budget_id = $1 AND recurring_bill_id = $2
					LIMIT 1
				`, *monthlyBudgetID, billID); err == nil {
					id := toInt64(lRow["id"])
					lineID = &id
					if lRow["matched_transaction_id"] != nil {
						_, _ = d.db.Exec(ctx, `
							INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
							VALUES ($1, $2) ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
						`, id, toInt64(lRow["matched_transaction_id"]))
					}
				}
			}

			var allLinked []map[string]any
			if lineID != nil {
				if occMatchedTxID != nil {
					_, _ = d.db.Exec(ctx, `
						INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
						VALUES ($1, $2) ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
					`, *lineID, *occMatchedTxID)
				}
				for _, tx := range groupedTxs {
					_, _ = d.db.Exec(ctx, `
						INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
						VALUES ($1, $2) ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
					`, *lineID, toInt64(tx["id"]))
				}
				allLinked, _ = queryRowsMaps(ctx, d.db, `
					SELECT t.id, t.posted_date, t.amount
					FROM fin.monthly_line_transactions mlt
					JOIN fin.transactions t ON t.id = mlt.transaction_id
					WHERE mlt.monthly_budget_line_id = $1
					ORDER BY t.posted_date DESC, t.id DESC
				`, *lineID)
			} else {
				allLinked = append(allLinked, groupedTxs...)
				if occMatchedTxID != nil {
					seen := false
					for _, t := range allLinked {
						if toInt64(t["id"]) == *occMatchedTxID {
							seen = true
							break
						}
					}
					if !seen {
						if prevTx, err := queryRowMap(ctx, d.db, `SELECT id, posted_date, amount FROM fin.transactions WHERE id = $1`, *occMatchedTxID); err == nil {
							allLinked = append(allLinked, prevTx)
						}
					}
				}
				sort.Slice(allLinked, func(i, j int) bool {
					di := toString(allLinked[i]["posted_date"])
					dj := toString(allLinked[j]["posted_date"])
					if di != dj {
						return di > dj
					}
					return toInt64(allLinked[i]["id"]) > toInt64(allLinked[j]["id"])
				})
			}
			if len(allLinked) == 0 {
				continue
			}

			var actualSum float64
			var paidDate time.Time
			linkedTxIDs := make([]int64, 0, len(allLinked))
			for _, t := range allLinked {
				actualSum += math.Abs(toFloat(t["amount"]))
				dt := parseDateOrToday(toString(t["posted_date"]))
				if dt.After(paidDate) {
					paidDate = dt
				}
				linkedTxIDs = append(linkedTxIDs, toInt64(t["id"]))
			}
			actual := round2(actualSum)
			primaryTxID := toInt64(allLinked[0]["id"])

			_, _ = d.db.Exec(ctx, `
				UPDATE fin.recurring_bill_occurrences
				SET is_paid = TRUE, actual_amount = $1, paid_date = $2, matched_transaction_id = $3, updated_at = NOW()
				WHERE id = $4
			`, actual, paidDate, primaryTxID, occID)

			_, _ = d.db.Exec(ctx, `
				UPDATE fin.recurring_bills
				SET last_seen_tx_id = $1, last_seen_at = NOW(), updated_at = NOW()
				WHERE id = $2
			`, primaryTxID, billID)

			if lineID != nil {
				_, _ = d.db.Exec(ctx, `
					UPDATE fin.monthly_budget_lines
					SET is_paid = TRUE, actual_amount = $1, paid_date = $2, matched_transaction_id = $3, updated_at = NOW()
					WHERE id = $4
				`, actual, paidDate, primaryTxID, *lineID)
			}

			creepDetected := false
			if expected > 0 && actual > expected {
				delta := round2(actual - expected)
				pctInc := delta / expected
				if pctInc > 0.05 && delta > 3.00 {
					creepDetected = true
					if d.maybeInsertBillCreepInsight(ctx, billID, billName, monthStart, paidDate, primaryTxID, linkedTxIDs, expected, actual, delta, pctInc, true) {
						billCreepAlerts++
					}
				}
			}

			matchedBills = append(matchedBills, map[string]any{
				"recurring_bill_id": billID,
				"bill_name":         billName,
				"transaction_id":    primaryTxID,
				"transaction_ids":   linkedTxIDs,
				"linked_count":      len(linkedTxIDs),
				"grouped":           true,
				"expected_amount":   expected,
				"actual_amount":     actual,
				"paid_date":         paidDate.Format("2006-01-02"),
				"bill_creep":        creepDetected,
				"price_changed":     false,
			})
			continue
		}

		// Standard single-transaction bill matching
		var bestTx map[string]any
		bestScore := 0.0
		for _, tx := range txCandidates {
			txID := toInt64(tx["id"])
			if usedTxIDs[txID] {
				continue
			}
			if toBool(tx["is_transfer"]) && matchPattern == "" {
				continue
			}
			txText := strings.TrimSpace(toString(tx["merchant_name"]) + " " + toString(tx["description"]))
			explicitHit := false
			var nameScore float64
			if matchPattern != "" {
				if !recPatternMatches(matchPattern, txText) {
					continue
				}
				explicitHit = true
				nameScore = 0.95
			} else {
				s1 := recMerchantSimilarity(billName, toString(tx["merchant_name"]))
				s2 := recMerchantSimilarity(billName, txText)
				nameScore = math.Max(s1, s2)
				if nameScore < 0.55 {
					continue
				}
			}

			actual := math.Abs(round2(toFloat(tx["amount"])))
			amtScore := 0.5
			if expected > 0 {
				pctDiff := math.Abs(actual-expected) / expected
				if isVariable {
					if pctDiff > 0.25 {
						continue
					}
				} else {
					allowCreep := (explicitHit || nameScore >= 0.80) && actual > expected
					maxTol := 0.05
					if allowCreep {
						maxTol = 0.25
					}
					if pctDiff > maxTol {
						continue
					}
				}
				amtScore = math.Max(0.0, 1.0-pctDiff)
			}

			acctBonus := 0.0
			if billAccountID != nil && toInt64(tx["account_id"]) == *billAccountID {
				acctBonus = 0.15
			}
			score := (0.55 * nameScore) + (0.30 * amtScore) + acctBonus
			if score > bestScore {
				bestScore = score
				bestTx = tx
			}
		}

		if bestTx == nil {
			continue
		}

		txID := toInt64(bestTx["id"])
		usedTxIDs[txID] = true
		actual := math.Abs(round2(toFloat(bestTx["amount"])))
		paidDate := parseDateOrToday(toString(bestTx["posted_date"]))

		_, _ = d.db.Exec(ctx, `
			UPDATE fin.recurring_bill_occurrences
			SET is_paid = TRUE, actual_amount = $1, paid_date = $2, matched_transaction_id = $3, updated_at = NOW()
			WHERE id = $4
		`, actual, paidDate, txID, occID)

		priceDrifted := !isVariable && math.Abs(actual-billExpected) >= 0.01
		if priceDrifted {
			_, _ = d.db.Exec(ctx, `
				UPDATE fin.recurring_bills
				SET previous_expected_amount = expected_amount,
					expected_amount = $1,
					price_review_status = 'needs_review',
					price_changed_at = NOW(),
					last_seen_tx_id = $2,
					last_seen_at = NOW(),
					updated_at = NOW()
				WHERE id = $3
			`, actual, txID, billID)
			priceDriftUpdates++
		} else {
			_, _ = d.db.Exec(ctx, `
				UPDATE fin.recurring_bills
				SET last_seen_tx_id = $1, last_seen_at = NOW(), updated_at = NOW()
				WHERE id = $2
			`, txID, billID)
		}

		if monthlyBudgetID != nil {
			var updLineID int64
			err := d.db.QueryRow(ctx, `
				UPDATE fin.monthly_budget_lines
				SET is_paid = TRUE,
					actual_amount = $1,
					paid_date = $2,
					matched_transaction_id = $3,
					price_changed = CASE WHEN $4 THEN TRUE ELSE price_changed END,
					previous_amount = CASE WHEN $5 THEN COALESCE(previous_amount, expected_amount) ELSE previous_amount END,
					updated_at = NOW()
				WHERE monthly_budget_id = $6
				  AND recurring_bill_id = $7
				RETURNING id
			`, actual, paidDate, txID, priceDrifted, priceDrifted, *monthlyBudgetID, billID).Scan(&updLineID)
			if err == nil {
				_, _ = d.db.Exec(ctx, `
					INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
					VALUES ($1, $2) ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
				`, updLineID, txID)
			}
		}

		creepDetected := false
		if expected > 0 && actual > expected {
			delta := round2(actual - expected)
			pctInc := delta / expected
			if pctInc > 0.05 && delta > 3.00 {
				creepDetected = true
				if d.maybeInsertBillCreepInsight(ctx, billID, billName, monthStart, paidDate, txID, nil, expected, actual, delta, pctInc, false) {
					billCreepAlerts++
				}
			}
		}

		matchedBills = append(matchedBills, map[string]any{
			"recurring_bill_id": billID,
			"bill_name":         billName,
			"transaction_id":    txID,
			"expected_amount":   expected,
			"actual_amount":     actual,
			"paid_date":         paidDate.Format("2006-01-02"),
			"bill_creep":        creepDetected,
			"price_changed":     priceDrifted,
		})
	}

	return map[string]any{
		"budget_month":        monthStart.Format("2006-01-02"),
		"occurrences_ensured": occurrencesEnsured,
		"matched_count":       len(matchedBills),
		"bill_creep_alerts":   billCreepAlerts,
		"price_drift_updates": priceDriftUpdates,
		"matched_bills":       matchedBills,
	}, nil
}

func (d *Domain) maybeInsertBillCreepInsight(
	ctx context.Context,
	billID int64,
	billName string,
	monthStart, paidDate time.Time,
	txID int64,
	linkedTxIDs []int64,
	expected, actual, delta, pctInc float64,
	grouped bool,
) bool {
	var existingID int64
	err := d.db.QueryRow(ctx, `
		SELECT id FROM ops.ai_insights
		WHERE kind = 'bill_creep'
		  AND metadata->>'recurring_bill_id' = $1
		  AND metadata->>'budget_month' = $2
		LIMIT 1
	`, strconv.FormatInt(billID, 10), monthStart.Format("2006-01-02")).Scan(&existingID)
	if err == nil {
		return false
	}

	severity := "warning"
	if pctInc >= 0.15 {
		severity = "alert"
	}
	pctDisp := math.Round(pctInc*1000) / 10
	title := fmt.Sprintf("Bill creep detected: %s (+$%.2f)", billName, delta)
	var body string
	if grouped {
		body = fmt.Sprintf(
			"%s billed $%.2f across %d charges through %s, which is $%.2f (+%.1f%%) above the expected $%.2f for %s.",
			billName, actual, len(linkedTxIDs), paidDate.Format("2006-01-02"), delta, pctDisp, expected, monthStart.Format("January 2006"),
		)
	} else {
		body = fmt.Sprintf(
			"%s billed $%.2f on %s, which is $%.2f (+%.1f%%) above the expected $%.2f for %s. Review the latest statement for rate hikes or added fees.",
			billName, actual, paidDate.Format("2006-01-02"), delta, pctDisp, expected, monthStart.Format("January 2006"),
		)
	}
	meta := map[string]any{
		"recurring_bill_id":      billID,
		"budget_month":           monthStart.Format("2006-01-02"),
		"matched_transaction_id": txID,
		"expected_amount":        fmt.Sprintf("%.2f", expected),
		"actual_amount":          fmt.Sprintf("%.2f", actual),
		"delta":                  fmt.Sprintf("%.2f", delta),
		"pct_increase":           pctDisp,
	}
	if len(linkedTxIDs) > 0 {
		meta["matched_transaction_ids"] = linkedTxIDs
	}
	metaJSON, _ := json.Marshal(meta)
	_, err = d.db.Exec(ctx, `
		INSERT INTO ops.ai_insights (kind, severity, title, body, estimated_monthly_savings, source, metadata)
		VALUES ('bill_creep', $1, $2, $3, $4, 'reconciler', $5::jsonb)
	`, severity, title, body, delta, string(metaJSON))
	return err == nil
}

func (d *Domain) matchReceiptToTransaction(ctx context.Context, receiptID int64) (*int64, float64, error) {
	rcpt, err := queryRowMap(ctx, d.db, `
		SELECT id, merchant_name, receipt_date, total, tip, matched_transaction_id
		FROM fin.receipts
		WHERE id = $1
		LIMIT 1
	`, receiptID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, nil
		}
		return nil, 0, err
	}

	rcptDate := parseDateOrToday(toString(rcpt["receipt_date"]))
	rcptTotal := math.Abs(round2(toFloat(rcpt["total"])))
	rcptMerchant := toString(rcpt["merchant_name"])
	startD := rcptDate.AddDate(0, 0, -4)
	endD := rcptDate.AddDate(0, 0, 4)

	candidates, err := queryRowsMaps(ctx, d.db, `
		SELECT t.id, t.posted_date, t.transacted_date, t.amount, t.merchant_name,
		       t.description, COALESCE(c.name, '') AS category_name
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND (t.posted_date BETWEEN $1 AND $2 OR t.transacted_date BETWEEN $1 AND $2)
		  AND t.amount < 0
		  AND t.is_transfer = FALSE
		  AND NOT EXISTS (
		      SELECT 1 FROM fin.receipts r
		      WHERE r.matched_transaction_id = t.id AND r.id <> $3
		  )
		ORDER BY t.posted_date ASC, t.id ASC
	`, startD, endD, receiptID)
	if err != nil {
		return nil, 0, err
	}

	var bestTxID *int64
	bestConf := 0.0

	for _, tx := range candidates {
		txAmt := math.Abs(round2(toFloat(tx["amount"])))
		amtDiff := math.Abs(txAmt - rcptTotal)
		usedTipTol := false
		var amtScore float64

		if amtDiff <= 0.05 {
			amtScore = 1.0 - amtDiff
		} else if rcptTotal > 0 && txAmt > rcptTotal && (txAmt-rcptTotal)/rcptTotal <= 0.25 {
			usedTipTol = true
			tipPct := (txAmt - rcptTotal) / rcptTotal
			base := 0.76
			if strings.Contains(strings.ToLower(toString(tx["category_name"])), "dining") {
				base = 0.84
			}
			amtScore = base - (tipPct * 0.20)
		} else {
			continue
		}

		m1 := recMerchantSimilarity(rcptMerchant, toString(tx["merchant_name"]))
		m2 := recMerchantSimilarity(rcptMerchant, toString(tx["description"]))
		merchantScore := math.Max(m1, m2)
		if usedTipTol && merchantScore < 0.45 {
			continue
		}

		postedDate := parseDateOrToday(toString(tx["posted_date"]))
		refDate := postedDate
		if s := strings.TrimSpace(toString(tx["transacted_date"])); s != "" {
			refDate = parseDateOrToday(s)
		}
		d1 := absDays(postedDate, rcptDate)
		d2 := absDays(refDate, rcptDate)
		daysDiff := d1
		if d2 < daysDiff {
			daysDiff = d2
		}
		if daysDiff > 4 {
			continue
		}
		dateScore := math.Max(0.0, 1.0-(float64(daysDiff)*0.08))
		conf := math.Min(0.9999, (0.50*amtScore)+(0.35*merchantScore)+(0.15*dateScore))
		if conf > bestConf {
			bestConf = conf
			id := toInt64(tx["id"])
			bestTxID = &id
		}
	}

	if bestTxID == nil || bestConf < 0.55 {
		return nil, 0, nil
	}

	roundedConf := round4(bestConf)
	if _, err := d.db.Exec(ctx, `
		UPDATE fin.receipts
		SET matched_transaction_id = $1,
			match_confidence = $2,
			status = 'matched',
			updated_at = NOW()
		WHERE id = $3
	`, *bestTxID, roundedConf, receiptID); err != nil {
		return nil, 0, err
	}
	return bestTxID, roundedConf, nil
}

func (d *Domain) runDebtAutoAmortization(ctx context.Context) (map[string]any, error) {
	return d.autoAmortizeDebts(ctx, nil)
}

func (d *Domain) autoAmortizeDebts(ctx context.Context, accountID *int64) (map[string]any, error) {
	var profiles []map[string]any
	var err error
	if accountID != nil {
		profiles, err = queryRowsMaps(ctx, d.db, `
			SELECT dp.id AS profile_id, dp.account_id, dp.apr, dp.escrow_monthly, dp.pmi_monthly,
			       dp.escrow_balance, dp.payment_match_pattern, dp.last_amortized_tx_id,
			       dp.last_amortized_date, a.name AS account_name, a.current_balance
			FROM fin.debt_profiles dp
			JOIN fin.accounts a ON a.id = dp.account_id
			WHERE dp.auto_amortize = TRUE
			  AND a.is_active = TRUE
			  AND TRIM(dp.payment_match_pattern) <> ''
			  AND dp.account_id = $1
			ORDER BY dp.account_id ASC
		`, *accountID)
	} else {
		profiles, err = queryRowsMaps(ctx, d.db, `
			SELECT dp.id AS profile_id, dp.account_id, dp.apr, dp.escrow_monthly, dp.pmi_monthly,
			       dp.escrow_balance, dp.payment_match_pattern, dp.last_amortized_tx_id,
			       dp.last_amortized_date, a.name AS account_name, a.current_balance
			FROM fin.debt_profiles dp
			JOIN fin.accounts a ON a.id = dp.account_id
			WHERE dp.auto_amortize = TRUE
			  AND a.is_active = TRUE
			  AND TRIM(dp.payment_match_pattern) <> ''
			ORDER BY dp.account_id ASC
		`)
	}
	if err != nil {
		return nil, err
	}

	appliedEvents := make([]map[string]any, 0)
	epochFloor := time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, dp := range profiles {
		debtAccountID := toInt64(dp["account_id"])
		profileID := toInt64(dp["profile_id"])
		pattern := strings.TrimSpace(toString(dp["payment_match_pattern"]))
		if pattern == "" {
			continue
		}

		aprRaw := math.Max(0, toFloat(dp["apr"]))
		annualRate := aprRaw
		if aprRaw > 1.0 {
			annualRate = aprRaw / 100.0
		}
		escrowMonthly := math.Max(0, round2(toFloat(dp["escrow_monthly"])))
		pmiMonthly := math.Max(0, round2(toFloat(dp["pmi_monthly"])))
		escrowPMITotal := round2(escrowMonthly + pmiMonthly)

		var escrowBalance *float64
		if dp["escrow_balance"] != nil {
			eb := round2(toFloat(dp["escrow_balance"]))
			escrowBalance = &eb
		}
		balance := math.Abs(round2(toFloat(dp["current_balance"])))

		cutoffDate := epochFloor
		var lastDate *time.Time
		if s := strings.TrimSpace(toString(dp["last_amortized_date"])); s != "" {
			t := parseDateOrToday(s)
			cutoffDate = t
			lastDate = &t
		}
		var lastTxID *int64
		if dp["last_amortized_tx_id"] != nil {
			v := toInt64(dp["last_amortized_tx_id"])
			lastTxID = &v
		}

		txs, err := queryRowsMaps(ctx, d.db, `
			SELECT t.id, t.posted_date, t.amount, t.merchant_name, t.description
			FROM fin.transactions t
			JOIN fin.accounts a ON a.id = t.account_id
			WHERE a.is_active = TRUE
			  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
			  AND t.account_id <> $1
			  AND t.amount < 0
			  AND t.posted_date > $2
			  AND NOT EXISTS (
			      SELECT 1 FROM fin.debt_reconciliations dr
			      WHERE dr.transaction_id = t.id
			  )
			ORDER BY t.posted_date ASC, t.id ASC
		`, debtAccountID, cutoffDate)
		if err != nil {
			return nil, err
		}

		debtChanged := false
		for _, tx := range txs {
			txText := strings.TrimSpace(toString(tx["merchant_name"]) + " " + toString(tx["description"]))
			if !recPatternMatches(pattern, txText) {
				continue
			}
			payment := math.Abs(round2(toFloat(tx["amount"])))
			if payment <= 0 {
				continue
			}

			// PITI amortization math: subtract escrow + PMI + monthly interest before reducing principal.
			prevBalance := balance
			escrowPortion := round2(math.Min(payment, escrowPMITotal))
			piPayment := round2(math.Max(0, payment-escrowPortion))
			monthlyInterest := round2(prevBalance * annualRate / 12.0)
			principal := round2(math.Max(0, piPayment-monthlyInterest))
			newBalance := round2(math.Max(0, prevBalance-principal))
			if escrowBalance != nil && escrowMonthly > 0 {
				eb := round2(*escrowBalance + math.Min(payment, escrowMonthly))
				escrowBalance = &eb
			}

			txID := toInt64(tx["id"])
			recDate := parseDateOrToday(toString(tx["posted_date"]))
			label := truncateStr(firstNonEmpty(
				strings.TrimSpace(toString(tx["merchant_name"])),
				strings.TrimSpace(toString(tx["description"])),
				"Ledger payment",
			), 120)

			var escrowPaidArg any
			if escrowPortion > 0 {
				escrowPaidArg = escrowPortion
			}
			if _, err := d.db.Exec(ctx, `
				INSERT INTO fin.debt_reconciliations (
					account_id, reconcile_date, kind, previous_balance, new_balance,
					payment_amount, principal_paid, interest_paid, escrow_paid, transaction_id, notes
				)
				VALUES ($1, $2, 'auto_payment', $3, $4, $5, $6, $7, $8, $9, $10)
			`, debtAccountID, recDate, prevBalance, newBalance, payment, principal, monthlyInterest, escrowPaidArg, txID, "Auto-amortized from "+label); err != nil {
				return nil, err
			}

			_, _ = d.db.Exec(ctx, `
				INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
				VALUES ($1, $2, $3, 'auto_amortize')
				ON CONFLICT (account_id, snapshot_date)
				DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
			`, debtAccountID, recDate, newBalance)

			balance = newBalance
			txIDCopy := txID
			lastTxID = &txIDCopy
			recDateCopy := recDate
			lastDate = &recDateCopy
			debtChanged = true

			appliedEvents = append(appliedEvents, map[string]any{
				"account_id":       debtAccountID,
				"account_name":     toString(dp["account_name"]),
				"transaction_id":   txID,
				"reconcile_date":   recDate.Format("2006-01-02"),
				"previous_balance": prevBalance,
				"new_balance":      newBalance,
				"payment_amount":   payment,
				"principal_paid":   principal,
				"interest_paid":    monthlyInterest,
				"escrow_paid":      escrowPortion,
			})
		}

		if debtChanged {
			_, _ = d.db.Exec(ctx, `
				UPDATE fin.accounts SET current_balance = $1, updated_at = NOW() WHERE id = $2
			`, balance, debtAccountID)
			_, _ = d.db.Exec(ctx, `
				UPDATE fin.debt_profiles
				SET last_amortized_tx_id = $1,
					last_amortized_date = $2,
					escrow_balance = COALESCE($3, escrow_balance),
					updated_at = NOW()
				WHERE id = $4
			`, lastTxID, lastDate, escrowBalance, profileID)
		}
	}

	return map[string]any{
		"debts_checked":    len(profiles),
		"payments_applied": len(appliedEvents),
		"events":           appliedEvents,
	}, nil
}

func (d *Domain) runReconciler(ctx context.Context) (map[string]any, error) {
	categorized, err := d.applyRulesToUncategorized(ctx)
	if err != nil {
		return nil, err
	}
	transfersPaired, err := d.detectAndPairTransfers(ctx, 4)
	if err != nil {
		return nil, err
	}
	billsRes, err := d.autoMatchRecurringBills(ctx, currentMonthStart())
	if err != nil {
		return nil, err
	}
	debtsRes, err := d.runDebtAutoAmortization(ctx)
	if err != nil {
		return nil, err
	}

	receiptsMatched := 0
	unmatched, err := queryRowsMaps(ctx, d.db, `
		SELECT id FROM fin.receipts
		WHERE matched_transaction_id IS NULL
		  AND status IN ('parsed', 'needs_review')
	`)
	if err == nil {
		for _, r := range unmatched {
			txID, _, mErr := d.matchReceiptToTransaction(ctx, toInt64(r["id"]))
			if mErr == nil && txID != nil {
				receiptsMatched++
			}
		}
	}

	return map[string]any{
		"categorized":      categorized,
		"transfers_paired": transfersPaired,
		"bills":            billsRes,
		"debts_amortized":  debtsRes,
		"receipts_matched": receiptsMatched,
	}, nil
}

// ============================================================================
// AI Intake Processing, Apply, Asset Valuations, Monthly Budget Review
// ============================================================================

const intakeSystemPrompt = `You are a precise household financial document extraction engine.
Classify the uploaded image, PDF, or email text into exactly one of:
- "paystub"
- "tax_form"
- "receipt"
- "bill_statement"

Always return a single valid JSON object with this envelope:
{
  "detected_type": "paystub" | "tax_form" | "receipt" | "bill_statement",
  "confidence": 0.95,
  "data": { ... }
}

Follow the exact schema for "data" based on detected_type:

1. If detected_type == "paystub":
{
  "earner_name": "string",
  "employer_name": "string",
  "pay_date": "YYYY-MM-DD",
  "period_start": "YYYY-MM-DD or null",
  "period_end": "YYYY-MM-DD or null",
  "gross_pay": 0.00,
  "pretax_deductions": 0.00,
  "federal_tax_withheld": 0.00,
  "state_tax_withheld": 0.00,
  "local_tax_withheld": 0.00,
  "state_code": "2-letter state code e.g. ID or UT",
  "social_security_tax": 0.00,
  "medicare_tax": 0.00,
  "posttax_deductions": 0.00,
  "net_pay": 0.00,
  "trad_401k": 0.00,
  "roth_401k": 0.00,
  "employer_401k_match": 0.00,
  "hsa_employee": 0.00,
  "hsa_employer": 0.00,
  "fsa_dependent_care": 0.00,
  "health_insurance": 0.00,
  "bonus_pay": 0.00,
  "ytd_gross": null,
  "ytd_net": null,
  "ytd_federal_tax": null,
  "ytd_state_tax": null,
  "ytd_fica_tax": null,
  "ytd_401k": null,
  "lines": [
    {"section": "earning|pretax|tax|posttax|employer", "label": "string", "current_amount": 0.00, "ytd_amount": null}
  ]
}
(For paystubs: ALWAYS extract BOTH current AND ytd_amount on EVERY line item in "lines", plus top-level ytd_gross, ytd_net, ytd_federal_tax, ytd_state_tax, ytd_fica_tax, and ytd_401k whenever shown on the stub. ALWAYS extract local_tax_withheld if any city/county/local tax appears, and capture EVERY line item on the paystub in "lines" — including local taxes, dental, vision, ESPP, life/disability insurance, 529 payroll deductions, bonus pay, employer benefits, etc. If the stub is a bonus paycheck, populate "bonus_pay" with the bonus amount.)

2. If detected_type == "tax_form":
{
  "tax_year": 2026,
  "form_type": "W-2|1099-INT|1099-DIV|1099-B|1099-NEC|1099-MISC|1098|1098-E|1098-T|5498-SA|other",
  "issuer_name": "string",
  "recipient_name": "string",
  "state_code": "2-letter state code or empty",
  "fields": {
    "wages": 0.00,
    "federal_withheld": 0.00,
    "state_withheld": 0.00,
    "interest": 0.00,
    "dividends": 0.00,
    "mortgage_interest": 0.00,
    "student_loan_interest": 0.00
  }
}
(Include only the numeric/string fields present on the form inside "fields".)

3. If detected_type == "receipt":
{
  "merchant_name": "string",
  "receipt_date": "YYYY-MM-DD",
  "subtotal": 0.00,
  "tax": 0.00,
  "tip": 0.00,
  "total": 0.00,
  "payment_method": "string",
  "card_last4": "4 digits or empty",
  "items": [
    {
      "raw_name": "string",
      "normalized_name": "clean readable item name",
      "quantity": 1,
      "unit": "ea",
      "unit_price": 0.00,
      "line_total": 0.00,
      "category_hint": "Food & Groceries | Dining & Going Out | Shopping & Household | etc."
    }
  ]
}

4. If detected_type == "bill_statement":
{
  "provider_name": "string (e.g. PennyMac, Sparklight, Aidvantage)",
  "statement_date": "YYYY-MM-DD",
  "due_date": "YYYY-MM-DD or null",
  "total_amount": 0.00,
  "previous_amount": null,
  "is_loan_statement": false,
  "loan_type": "mortgage|student_loan|auto_loan|personal_loan|null",
  "principal_balance": null,
  "interest_rate_apr": null,
  "monthly_principal": null,
  "monthly_interest": null,
  "monthly_escrow": null,
  "monthly_pmi": null,
  "property_tax_monthly": null,
  "insurance_monthly": null,
  "escrow_balance": null,
  "payoff_date": "YYYY-MM-DD or null",
  "ytd_interest_paid": null,
  "ytd_property_tax_paid": null,
  "summary": "concise 1-2 sentence summary including notable PITI or bill changes",
  "lines": [
    {"line_label": "string", "line_type": "plan|device|tax_fee|discount|usage|charge", "amount": 0.00}
  ]
}
For mortgage or loan statements (e.g. PennyMac, SoFi, Aidvantage), set is_loan_statement=true and extract EVERY PITI component shown (principal_balance, interest_rate_apr as percentage like 6.25, monthly_principal, monthly_interest, monthly_escrow, monthly_pmi, property_tax_monthly, insurance_monthly, escrow_balance, payoff_date/maturity_date, ytd_interest_paid, ytd_property_tax_paid) and also include Principal, Interest, Escrow, PMI, and Fees as items in lines[].

Use positive numbers for amounts unless a discount/credit is explicitly negative.
Never fabricate values; use 0 or null when a field is absent.
If USER INSTRUCTIONS are provided, obey them carefully (for example, overriding earner name, tax year, or how to classify the document).`

func (d *Domain) processIntakeItem(ctx context.Context, itemID int64) (map[string]any, error) {
	doc, err := queryRowMap(ctx, d.db, `SELECT * FROM ops.intake_documents WHERE id = $1`, itemID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("Intake document %d not found.", itemID)
		}
		return nil, err
	}

	if _, err := d.db.Exec(ctx, `
		UPDATE ops.intake_documents
		SET status = 'processing', error_message = '', updated_at = NOW()
		WHERE id = $1
	`, itemID); err != nil {
		return nil, err
	}

	markFailed := func(procErr error) (map[string]any, error) {
		msg := truncateStr(procErr.Error(), 1000)
		d.logger.Warn("intake document processing failed", "doc_id", itemID, "err", msg)
		failedRow, qErr := queryRowMap(ctx, d.db, `
			UPDATE ops.intake_documents
			SET status = 'failed', error_message = $1, updated_at = NOW()
			WHERE id = $2
			RETURNING `+intakeListCols, msg, itemID)
		if qErr != nil {
			return map[string]any{"id": itemID, "status": "failed", "error_message": msg}, procErr
		}
		return failedRow, procErr
	}

	mimeType := strings.ToLower(strings.TrimSpace(toString(doc["mime_type"])))
	fileB64 := strings.TrimSpace(toString(doc["file_bytes_b64"]))
	var inlineBytes []byte
	var inlineMime string
	extraDecodedText := ""

	if fileB64 != "" {
		if strings.HasPrefix(mimeType, "image/") || mimeType == "application/pdf" {
			decoded, decErr := base64.StdEncoding.DecodeString(fileB64)
			if decErr == nil && len(decoded) > 0 {
				inlineBytes = decoded
				inlineMime = mimeType
			}
		} else if strings.HasPrefix(mimeType, "text/") {
			if decoded, decErr := base64.StdEncoding.DecodeString(fileB64); decErr == nil {
				extraDecodedText = truncateStr(string(decoded), 30000)
			}
		}
	}

	hintType := strings.TrimSpace(toString(doc["hint_type"]))
	if hintType == "" {
		hintType = "auto"
	}
	userInstructions := strings.TrimSpace(toString(doc["user_instructions"]))
	rawText := strings.TrimSpace(toString(doc["raw_text"]))
	filename := strings.TrimSpace(toString(doc["filename"]))
	source := strings.TrimSpace(toString(doc["source"]))
	if source == "" {
		source = "upload"
	}

	sections := []string{
		fmt.Sprintf("Document metadata: filename=%q, source=%q, hint_type=%q.", filename, source, hintType),
	}
	if validIntakeTypes[hintType] {
		sections = append(sections, fmt.Sprintf("Hint: The user indicated this is likely a '%s' document (verify against content).", hintType))
	}
	if userInstructions != "" {
		sections = append(sections, "=== USER INSTRUCTIONS (HIGH PRIORITY — FOLLOW CAREFULLY) ===\n"+userInstructions+"\n=== END USER INSTRUCTIONS ===")
	}
	combinedText := strings.TrimSpace(strings.Join(nonEmptySlice(rawText, extraDecodedText), "\n\n"))
	if combinedText != "" {
		sections = append(sections, "=== DOCUMENT / EMAIL TEXT ===\n"+truncateStr(combinedText, 35000)+"\n=== END DOCUMENT TEXT ===")
	}
	sections = append(sections, "Return ONLY the structured JSON envelope.")
	userPrompt := strings.Join(sections, "\n\n")

	parsed, _, err := d.callGeminiJSON(ctx, intakeSystemPrompt, userPrompt, inlineMime, inlineBytes, false)
	if err != nil {
		return markFailed(err)
	}

	rawDetected := strings.ToLower(strings.TrimSpace(toString(parsed["detected_type"])))
	if !validIntakeTypes[rawDetected] {
		if validIntakeTypes[hintType] {
			rawDetected = hintType
		} else {
			rawDetected = "receipt"
		}
	}

	dataObj, ok := parsed["data"].(map[string]any)
	if !ok || dataObj == nil {
		dataObj = make(map[string]any)
		for k, v := range parsed {
			if k != "detected_type" && k != "confidence" {
				dataObj[k] = v
			}
		}
	}

	var confArg any
	if parsed["confidence"] != nil {
		c := toFloat(parsed["confidence"])
		if c > 1.0 {
			c = c / 100.0
		}
		c = math.Max(0.0, math.Min(1.0, c))
		confArg = round4(c)
	}

	dataBytes, _ := json.Marshal(dataObj)
	updated, err := queryRowMap(ctx, d.db, `
		UPDATE ops.intake_documents
		SET detected_type = $1,
			extracted_json = $2::jsonb,
			confidence = $3,
			status = 'needs_review',
			error_message = '',
			updated_at = NOW()
		WHERE id = $4
		RETURNING `+intakeListCols, rawDetected, string(dataBytes), confArg, itemID)
	if err != nil {
		return markFailed(err)
	}
	return updated, nil
}

func mergeExtracted(base, overrides map[string]any) map[string]any {
	merged := make(map[string]any, len(base))
	for k, v := range base {
		merged[k] = v
	}
	for k, v := range overrides {
		if k == "fields" {
			vm, okV := v.(map[string]any)
			bm, okB := merged["fields"].(map[string]any)
			if okV && okB {
				fm := make(map[string]any, len(bm)+len(vm))
				for fk, fv := range bm {
					fm[fk] = fv
				}
				for fk, fv := range vm {
					fm[fk] = fv
				}
				merged["fields"] = fm
				continue
			}
		}
		merged[k] = v
	}
	return merged
}

func (d *Domain) applyIntakeDocument(ctx context.Context, docID int64, overrides map[string]any) (map[string]any, error) {
	doc, err := queryRowMap(ctx, d.db, `SELECT * FROM ops.intake_documents WHERE id = $1`, docID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("Intake document %d not found.", docID)
		}
		return nil, err
	}

	extracted, _ := doc["extracted_json"].(map[string]any)
	if extracted == nil {
		extracted = map[string]any{}
	}
	merged := mergeExtracted(extracted, overrides)

	detectedType := strings.ToLower(strings.TrimSpace(firstNonEmpty(
		toString(overrides["detected_type"]),
		toString(doc["detected_type"]),
		toString(doc["hint_type"]),
	)))
	if !validIntakeTypes[detectedType] {
		return nil, fmt.Errorf("Unsupported or undetermined document type: %q", detectedType)
	}

	var targetTable string
	var targetID int64
	var record map[string]any
	var extra map[string]any

	switch detectedType {
	case "paystub":
		targetTable, targetID, record, extra, err = d.applyIntakePaystub(ctx, doc, merged)
	case "tax_form":
		targetTable, targetID, record, extra, err = d.applyIntakeTaxForm(ctx, doc, merged)
	case "receipt":
		targetTable, targetID, record, extra, err = d.applyIntakeReceipt(ctx, doc, merged)
	default:
		targetTable, targetID, record, extra, err = d.applyIntakeBillStatement(ctx, doc, merged)
	}
	if err != nil {
		return nil, err
	}

	mergedBytes, _ := json.Marshal(merged)
	updatedDoc, err := queryRowMap(ctx, d.db, `
		UPDATE ops.intake_documents
		SET detected_type = $1,
			extracted_json = $2::jsonb,
			status = 'applied',
			target_table = $3,
			target_id = $4,
			error_message = '',
			updated_at = NOW()
		WHERE id = $5
		RETURNING `+intakeListCols, detectedType, string(mergedBytes), targetTable, targetID, docID)
	if err != nil {
		return nil, err
	}

	resp := map[string]any{
		"ok":            true,
		"doc_id":        docID,
		"detected_type": detectedType,
		"status":        "applied",
		"target_table":  targetTable,
		"target_id":     targetID,
		"record":        record,
		"document":      updatedDoc,
	}
	for k, v := range extra {
		resp[k] = v
	}
	return resp, nil
}

func (d *Domain) applyIntakePaystub(ctx context.Context, doc, data map[string]any) (string, int64, map[string]any, map[string]any, error) {
	earnerName := strings.TrimSpace(toString(data["earner_name"]))
	if earnerName == "" {
		earnerName = "Household Earner"
	}
	employerName := strings.TrimSpace(toString(data["employer_name"]))
	payDate := parseDateOrToday(toString(data["pay_date"]))
	periodStart := parseOptionalDateAny(data["period_start"])
	periodEnd := parseOptionalDateAny(data["period_end"])

	grossPay := round2(toFloat(data["gross_pay"]))
	pretaxDed := round2(toFloat(data["pretax_deductions"]))
	fedTax := round2(toFloat(data["federal_tax_withheld"]))
	stateTax := round2(toFloat(data["state_tax_withheld"]))
	localTax := round2(toFloat(data["local_tax_withheld"]))
	stateCode := strings.ToUpper(truncateStr(strings.TrimSpace(toString(data["state_code"])), 10))
	if stateCode == "" {
		stateCode = "ID"
	}
	ssTax := round2(toFloat(data["social_security_tax"]))
	medicareTax := round2(toFloat(data["medicare_tax"]))
	posttaxDed := round2(toFloat(data["posttax_deductions"]))
	netPay := round2(toFloat(data["net_pay"]))
	trad401k := round2(toFloat(data["trad_401k"]))
	roth401k := round2(toFloat(data["roth_401k"]))
	emp401kMatch := round2(toFloat(data["employer_401k_match"]))
	hsaEmp := round2(toFloat(data["hsa_employee"]))
	hsaEr := round2(toFloat(data["hsa_employer"]))
	fsaDep := round2(toFloat(data["fsa_dependent_care"]))
	healthIns := round2(toFloat(data["health_insurance"]))
	bonusPay := round2(toFloat(data["bonus_pay"]))

	ytdGross := parseOptionalFloatPtr(data["ytd_gross"])
	ytdFedTax := parseOptionalFloatPtr(data["ytd_federal_tax"])
	ytdStateTax := parseOptionalFloatPtr(data["ytd_state_tax"])

	isBonus := bonusPay > 0 && bonusPay >= grossPay*0.5
	newSourceCreated := false
	var incomeSourceID *int64

	if data["income_source_id"] != nil && toInt64(data["income_source_id"]) > 0 {
		id := toInt64(data["income_source_id"])
		incomeSourceID = &id
	} else {
		existingSrc, err := queryRowMap(ctx, d.db, `
			SELECT id, employer_name
			FROM fin.income_sources
			WHERE is_active = TRUE
			  AND LOWER(TRIM(earner_name)) = LOWER(TRIM($1))
			  AND (
			      LOWER(TRIM(employer_name)) = LOWER(TRIM($2))
			      OR TRIM(employer_name) = ''
			  )
			ORDER BY CASE WHEN LOWER(TRIM(employer_name)) = LOWER(TRIM($2)) THEN 0 ELSE 1 END, id ASC
			LIMIT 1
		`, earnerName, employerName)
		if err == nil {
			id := toInt64(existingSrc["id"])
			incomeSourceID = &id
			if employerName != "" && strings.TrimSpace(toString(existingSrc["employer_name"])) == "" {
				_, _ = d.db.Exec(ctx, `UPDATE fin.income_sources SET employer_name = $1, updated_at = NOW() WHERE id = $2`, employerName, id)
			}
		} else {
			sourceName := earnerName
			if employerName != "" {
				sourceName = earnerName + " @ " + employerName
			}
			initNet, initRet, initMatch := 0.0, 0.0, 0.0
			if !isBonus {
				initNet = netPay
				initRet = round2(trad401k + roth401k)
				initMatch = emp401kMatch
			}
			var createdID int64
			if err := d.db.QueryRow(ctx, `
				INSERT INTO fin.income_sources (
					earner_name, source_name, employer_name, pay_cadence,
					net_per_paycheck, retirement_contrib_per_paycheck,
					employer_match_per_paycheck, is_active, notes
				)
				VALUES ($1, $2, $3, 'semi_monthly', $4, $5, $6, TRUE, 'Auto-created from paystub intake')
				RETURNING id
			`, earnerName, sourceName, employerName, initNet, initRet, initMatch).Scan(&createdID); err != nil {
				return "", 0, nil, nil, err
			}
			incomeSourceID = &createdID
			newSourceCreated = true
		}
	}

	var matchedTxID *int64
	if netPay > 0 {
		var txID int64
		err := d.db.QueryRow(ctx, `
			SELECT t.id
			FROM fin.transactions t
			JOIN fin.accounts a ON a.id = t.account_id
			WHERE a.is_active = TRUE
			  AND a.account_type IN ('checking', 'savings')
			  AND t.is_transfer = FALSE
			  AND t.amount > 0
			  AND t.posted_date BETWEEN $1 AND $2
			  AND ABS(t.amount - $3) <= 2.00
			  AND NOT EXISTS (SELECT 1 FROM fin.paystubs p WHERE p.matched_transaction_id = t.id)
			ORDER BY ABS(t.amount - $3) ASC, ABS(t.posted_date - $4::date) ASC
			LIMIT 1
		`, payDate.AddDate(0, 0, -4), payDate.AddDate(0, 0, 4), netPay, payDate).Scan(&txID)
		if err == nil {
			matchedTxID = &txID
		}
	}

	docSource := toString(doc["source"])
	mimeType := strings.ToLower(toString(doc["mime_type"]))
	paystubSource := "camera_upload"
	switch {
	case docSource == "gmail":
		paystubSource = "gmail"
	case docSource == "camera":
		paystubSource = "camera_upload"
	case mimeType == "application/pdf":
		paystubSource = "pdf_upload"
	}

	rawExtBytes, _ := json.Marshal(data)
	paystub, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.paystubs (
			income_source_id, earner_name, employer_name, pay_date, period_start, period_end,
			gross_pay, pretax_deductions, federal_tax_withheld, state_tax_withheld,
			local_tax_withheld, state_code,
			social_security_tax, medicare_tax, posttax_deductions, net_pay,
			trad_401k, roth_401k, employer_401k_match, hsa_employee, hsa_employer,
			fsa_dependent_care, health_insurance, bonus_pay,
			ytd_gross, ytd_federal_tax, ytd_state_tax,
			matched_transaction_id, is_estimated, source, raw_extraction, notes
		)
		VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12,
			$13, $14, $15, $16,
			$17, $18, $19, $20, $21,
			$22, $23, $24,
			$25, $26, $27,
			$28, FALSE, $29, $30::jsonb, $31
		)
		RETURNING *
	`,
		incomeSourceID, earnerName, employerName, payDate, periodStart, periodEnd,
		grossPay, pretaxDed, fedTax, stateTax,
		localTax, stateCode,
		ssTax, medicareTax, posttaxDed, netPay,
		trad401k, roth401k, emp401kMatch, hsaEmp, hsaEr,
		fsaDep, healthIns, bonusPay,
		ytdGross, ytdFedTax, ytdStateTax,
		matchedTxID, paystubSource, string(rawExtBytes), strings.TrimSpace(toString(data["notes"])),
	)
	if err != nil {
		return "", 0, nil, nil, err
	}
	paystubID := toInt64(paystub["id"])

	if rawLines, ok := data["lines"].([]any); ok {
		for _, item := range rawLines {
			ln, ok := item.(map[string]any)
			if !ok {
				continue
			}
			label := strings.TrimSpace(toString(ln["label"]))
			if label == "" {
				continue
			}
			sec := strings.ToLower(strings.TrimSpace(toString(ln["section"])))
			if !validPaystubSecs[sec] {
				sec = "earning"
			}
			currAmt := round2(toFloat(ln["current_amount"]))
			ytdAmt := parseOptionalFloatPtr(ln["ytd_amount"])
			_, _ = d.db.Exec(ctx, `
				INSERT INTO fin.paystub_lines (paystub_id, section, label, current_amount, ytd_amount)
				VALUES ($1, $2, $3, $4, $5)
			`, paystubID, sec, truncateStr(label, 200), currAmt, ytdAmt)
		}
	}

	// Keep regular paycheck template fresh on non-bonus paystubs without corrupting it with bonus stubs
	if incomeSourceID != nil && !isBonus {
		breakdown := map[string]any{
			"gross_pay":            grossPay,
			"pretax_deductions":    pretaxDed,
			"federal_tax_withheld": fedTax,
			"state_tax_withheld":   stateTax,
			"local_tax_withheld":   localTax,
			"state_code":           stateCode,
			"social_security_tax":  ssTax,
			"medicare_tax":         medicareTax,
			"posttax_deductions":   posttaxDed,
			"net_pay":              netPay,
			"trad_401k":            trad401k,
			"roth_401k":            roth401k,
			"employer_401k_match":  emp401kMatch,
			"hsa_employee":         hsaEmp,
			"hsa_employer":         hsaEr,
			"fsa_dependent_care":   fsaDep,
			"health_insurance":     healthIns,
		}
		bdBytes, _ := json.Marshal(breakdown)
		retContrib := round2(trad401k + roth401k)
		_, _ = d.db.Exec(ctx, `
			UPDATE fin.income_sources
			SET net_per_paycheck = CASE WHEN $1 > 0 THEN $1 ELSE net_per_paycheck END,
				retirement_contrib_per_paycheck = CASE WHEN $2 > 0 THEN $2 ELSE retirement_contrib_per_paycheck END,
				employer_match_per_paycheck = CASE WHEN $3 > 0 THEN $3 ELSE employer_match_per_paycheck END,
				default_breakdown = $4::jsonb,
				updated_at = NOW()
			WHERE id = $5
		`, netPay, retContrib, emp401kMatch, string(bdBytes), *incomeSourceID)
	}

	extra := map[string]any{
		"income_source_id":       incomeSourceID,
		"new_source_created":     newSourceCreated,
		"matched_transaction_id": matchedTxID,
	}
	return "fin.paystubs", paystubID, paystub, extra, nil
}

func (d *Domain) applyIntakeTaxForm(ctx context.Context, doc, data map[string]any) (string, int64, map[string]any, map[string]any, error) {
	taxYear := int(toInt64(data["tax_year"]))
	if taxYear < 1990 || taxYear > 2100 {
		taxYear = time.Now().UTC().Year()
	}
	formType := strings.TrimSpace(toString(data["form_type"]))
	if !validTaxFormTypes[formType] {
		formType = "other"
	}
	fields, ok := data["fields"].(map[string]any)
	if !ok || fields == nil {
		fields = make(map[string]any)
		skip := map[string]bool{
			"tax_year": true, "form_type": true, "issuer_name": true,
			"recipient_name": true, "state_code": true, "notes": true,
		}
		for k, v := range data {
			if !skip[k] {
				fields[k] = v
			}
		}
	}
	fieldsBytes, _ := json.Marshal(fields)
	src := strings.TrimSpace(toString(doc["source"]))
	if src == "" {
		src = "upload"
	}

	taxDoc, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.tax_documents (
			tax_year, form_type, issuer_name, recipient_name, state_code,
			extracted_fields, source, notes
		)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8)
		RETURNING *
	`,
		taxYear,
		formType,
		strings.TrimSpace(toString(data["issuer_name"])),
		strings.TrimSpace(toString(data["recipient_name"])),
		strings.ToUpper(truncateStr(strings.TrimSpace(toString(data["state_code"])), 10)),
		string(fieldsBytes),
		src,
		strings.TrimSpace(toString(data["notes"])),
	)
	if err != nil {
		return "", 0, nil, nil, err
	}
	return "fin.tax_documents", toInt64(taxDoc["id"]), taxDoc, map[string]any{}, nil
}

func (d *Domain) applyIntakeReceipt(ctx context.Context, doc, data map[string]any) (string, int64, map[string]any, map[string]any, error) {
	merchantName := firstNonEmpty(strings.TrimSpace(toString(data["merchant_name"])), strings.TrimSpace(toString(doc["filename"])), "Receipt")
	receiptDate := parseDateOrToday(toString(data["receipt_date"]))
	subtotal := parseOptionalFloatPtr(data["subtotal"])
	tax := parseOptionalFloatPtr(data["tax"])
	tip := parseOptionalFloatPtr(data["tip"])
	total := round2(toFloat(data["total"]))
	payMethod := strings.TrimSpace(toString(data["payment_method"]))
	cardLast4 := truncateStr(strings.TrimSpace(toString(data["card_last4"])), 4)

	fileB64 := strings.TrimSpace(toString(doc["file_bytes_b64"]))
	var contentHash *string
	if fileB64 != "" {
		sum := sha256.Sum256([]byte(fileB64))
		h := hex.EncodeToString(sum[:])
		contentHash = &h
	}
	sourcePhotoRef := fmt.Sprintf("intake:%d", toInt64(doc["id"]))
	createdCategories := make([]string, 0)

	catRows, _ := queryRowsMaps(ctx, d.db, `SELECT id, name, LOWER(name) AS lname, is_active FROM fin.categories`)
	catMap := make(map[string]int64, len(catRows))
	activeCatMap := make(map[string]int64, len(catRows))
	for _, r := range catRows {
		ln := toString(r["lname"])
		cid := toInt64(r["id"])
		catMap[ln] = cid
		if toBool(r["is_active"]) {
			activeCatMap[ln] = cid
		}
	}

	resolveReceiptCategory := func(rawCatID any, hintStr string) *int64 {
		if rawCatID != nil && toInt64(rawCatID) > 0 {
			id := toInt64(rawCatID)
			return &id
		}
		cleanHint := truncateStr(strings.TrimSpace(reMultiWS.ReplaceAllString(hintStr, " ")), 60)
		if cleanHint == "" {
			return nil
		}
		lowerHint := strings.ToLower(cleanHint)
		if cid, ok := catMap[lowerHint]; ok {
			if _, isAct := activeCatMap[lowerHint]; !isAct {
				_, _ = d.db.Exec(ctx, `UPDATE fin.categories SET is_active = TRUE WHERE id = $1`, cid)
				activeCatMap[lowerHint] = cid
			}
			return &cid
		}
		if len(lowerHint) >= 4 {
			for existingLower, cid := range activeCatMap {
				if strings.Contains(existingLower, lowerHint) || (len(existingLower) >= 4 && strings.Contains(lowerHint, existingLower)) {
					c := cid
					return &c
				}
			}
		}
		if len(cleanHint) >= 3 && !genericCategoryHints[lowerHint] {
			var cid int64
			err := d.db.QueryRow(ctx, `
				INSERT INTO fin.categories (name, group_name, kind, monthly_target, color, sort_order)
				VALUES ($1, 'AI Discovered', 'expense', 0, '#a855f7', 85)
				ON CONFLICT (name) DO UPDATE SET is_active = TRUE
				RETURNING id
			`, cleanHint).Scan(&cid)
			if err == nil {
				catMap[lowerHint] = cid
				activeCatMap[lowerHint] = cid
				createdCategories = append(createdCategories, cleanHint)
				return &cid
			}
		}
		return nil
	}

	var receipt map[string]any
	if contentHash != nil {
		if ex, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.receipts WHERE content_hash = $1`, *contentHash); err == nil {
			receipt = ex
		}
	}

	if receipt == nil {
		rawBytes, _ := json.Marshal(data)
		var err error
		receipt, err = queryRowMap(ctx, d.db, `
			INSERT INTO fin.receipts (
				merchant_name, receipt_date, subtotal, tax, tip, total,
				payment_method, card_last4, source, source_photo_ref, content_hash,
				status, notes, raw_extraction
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'gemini_api', $9, $10, 'parsed', $11, $12::jsonb)
			RETURNING *
		`,
			merchantName, receiptDate, subtotal, tax, tip, total,
			payMethod, cardLast4, sourcePhotoRef, contentHash,
			strings.TrimSpace(toString(data["notes"])), string(rawBytes),
		)
		if err != nil {
			return "", 0, nil, nil, err
		}
		receiptID := toInt64(receipt["id"])

		if items, ok := data["items"].([]any); ok {
			for _, itRaw := range items {
				it, ok := itRaw.(map[string]any)
				if !ok {
					continue
				}
				rawName := strings.TrimSpace(firstNonEmpty(toString(it["raw_name"]), toString(it["normalized_name"])))
				if rawName == "" {
					continue
				}
				normName := strings.TrimSpace(firstNonEmpty(toString(it["normalized_name"]), rawName))
				hint := strings.TrimSpace(toString(it["category_hint"]))
				catID := resolveReceiptCategory(it["category_id"], hint)
				qty := toFloat(it["quantity"])
				if qty == 0 {
					qty = 1
				}
				unit := truncateStr(firstNonEmpty(strings.TrimSpace(toString(it["unit"])), "ea"), 24)
				unitPrice := parseOptionalFloatPtr(it["unit_price"])
				lineTotal := round2(toFloat(it["line_total"]))
				_, _ = d.db.Exec(ctx, `
					INSERT INTO fin.receipt_items (
						receipt_id, raw_name, normalized_name, quantity, unit,
						unit_price, line_total, category_id, category_hint
					)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
				`, receiptID, rawName, normName, qty, unit, unitPrice, lineTotal, catID, hint)
			}
		}
	}

	receiptID := toInt64(receipt["id"])
	matchedTxID, matchConf, _ := d.matchReceiptToTransaction(ctx, receiptID)
	if matchedTxID != nil {
		receipt["matched_transaction_id"] = *matchedTxID
		receipt["match_confidence"] = matchConf
		receipt["status"] = "matched"
	}
	return "fin.receipts", receiptID, receipt, map[string]any{
		"matched_transaction_id": matchedTxID,
		"match_confidence":       matchConf,
		"created_categories":     createdCategories,
	}, nil
}

func (d *Domain) applyIntakeBillStatement(ctx context.Context, doc, data map[string]any) (string, int64, map[string]any, map[string]any, error) {
	providerName := firstNonEmpty(strings.TrimSpace(toString(data["provider_name"])), strings.TrimSpace(toString(doc["filename"])), "Bill Statement")
	stmtDate := parseDateOrToday(toString(data["statement_date"]))
	dueDate := parseOptionalDateAny(data["due_date"])
	totalAmt := round2(toFloat(data["total_amount"]))
	if totalAmt == 0 {
		totalAmt = round2(toFloat(data["minimum_payment"]))
	}
	prevAmt := parseOptionalFloatPtr(data["previous_amount"])
	summary := strings.TrimSpace(toString(data["summary"]))
	stmtSource := "gemini_api"
	if toString(doc["source"]) == "gmail" {
		stmtSource = "email"
	}
	sourceRef := fmt.Sprintf("intake:%d", toInt64(doc["id"]))

	var recurringBillID *int64
	if bRow, err := queryRowMap(ctx, d.db, `
		SELECT id FROM fin.recurring_bills
		WHERE is_active = TRUE
		  AND (LOWER(name) ILIKE $1 OR (match_pattern <> '' AND LOWER($2) LIKE '%' || LOWER(match_pattern) || '%'))
		ORDER BY id ASC
		LIMIT 1
	`, "%"+providerName+"%", providerName); err == nil {
		id := toInt64(bRow["id"])
		recurringBillID = &id
	}

	if prevAmt == nil {
		if pRow, err := queryRowMap(ctx, d.db, `
			SELECT total_amount FROM fin.bill_statements
			WHERE LOWER(provider_name) = LOWER($1) AND statement_date < $2
			ORDER BY statement_date DESC, id DESC
			LIMIT 1
		`, providerName, stmtDate); err == nil {
			v := round2(toFloat(pRow["total_amount"]))
			prevAmt = &v
		}
	}

	rawBytes, _ := json.Marshal(data)
	stmt, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.bill_statements (
			recurring_bill_id, provider_name, statement_date, due_date,
			total_amount, previous_amount, source, source_ref, summary, raw_metadata
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb)
		ON CONFLICT (source_ref) DO UPDATE SET
			recurring_bill_id = EXCLUDED.recurring_bill_id,
			provider_name = EXCLUDED.provider_name,
			statement_date = EXCLUDED.statement_date,
			due_date = EXCLUDED.due_date,
			total_amount = EXCLUDED.total_amount,
			previous_amount = EXCLUDED.previous_amount,
			summary = EXCLUDED.summary,
			raw_metadata = EXCLUDED.raw_metadata
		RETURNING *
	`, recurringBillID, providerName, stmtDate, dueDate, totalAmt, prevAmt, stmtSource, sourceRef, summary, string(rawBytes))
	if err != nil {
		return "", 0, nil, nil, err
	}
	stmtID := toInt64(stmt["id"])

	_, _ = d.db.Exec(ctx, `DELETE FROM fin.bill_statement_lines WHERE bill_statement_id = $1`, stmtID)
	if lines, ok := data["lines"].([]any); ok {
		for _, lnRaw := range lines {
			ln, ok := lnRaw.(map[string]any)
			if !ok {
				continue
			}
			label := strings.TrimSpace(firstNonEmpty(toString(ln["line_label"]), toString(ln["label"])))
			if label == "" {
				continue
			}
			ltype := strings.ToLower(strings.TrimSpace(toString(ln["line_type"])))
			if !validBillLineTyps[ltype] {
				ltype = "charge"
			}
			_, _ = d.db.Exec(ctx, `
				INSERT INTO fin.bill_statement_lines (bill_statement_id, line_label, line_type, amount, notes)
				VALUES ($1, $2, $3, $4, $5)
			`, stmtID, truncateStr(label, 200), ltype, round2(toFloat(ln["amount"])), strings.TrimSpace(toString(ln["notes"])))
		}
	}

	// Mortgage / loan PITI statement reconciliation
	isLoan := toBool(data["is_loan_statement"])
	principalBal := parseOptionalFloatPtr(data["principal_balance"])
	monthlyEscrow := parseOptionalFloatPtr(data["monthly_escrow"])
	if monthlyEscrow == nil {
		monthlyEscrow = parseOptionalFloatPtr(data["escrow_monthly"])
	}
	monthlyPMI := parseOptionalFloatPtr(data["monthly_pmi"])
	if monthlyPMI == nil {
		monthlyPMI = parseOptionalFloatPtr(data["pmi_monthly"])
	}
	monthlyPrincipal := parseOptionalFloatPtr(data["monthly_principal"])
	monthlyInterest := parseOptionalFloatPtr(data["monthly_interest"])
	propTaxMo := parseOptionalFloatPtr(data["property_tax_monthly"])
	insMo := parseOptionalFloatPtr(data["insurance_monthly"])
	escrowBal := parseOptionalFloatPtr(data["escrow_balance"])
	aprRaw := parseOptionalFloatPtr(data["interest_rate_apr"])
	if aprRaw == nil {
		aprRaw = parseOptionalFloatPtr(data["interest_rate"])
	}
	payoffDt := parseOptionalDateAny(data["payoff_date"])
	loanType := strings.ToLower(strings.TrimSpace(toString(data["loan_type"])))
	explicitAccountID := toInt64(data["account_id"])

	var reconciledDebt map[string]any
	if isLoan || principalBal != nil || (monthlyEscrow != nil && *monthlyEscrow > 0) {
		var debtAcct map[string]any
		if explicitAccountID > 0 {
			debtAcct, _ = queryRowMap(ctx, d.db, `SELECT * FROM fin.accounts WHERE id = $1 AND is_active = TRUE AND is_asset = FALSE`, explicitAccountID)
		}
		if debtAcct == nil {
			debtAcct, _ = queryRowMap(ctx, d.db, `
				SELECT a.*
				FROM fin.accounts a
				LEFT JOIN fin.institutions i ON i.id = a.institution_id
				LEFT JOIN fin.debt_profiles dp ON dp.account_id = a.id
				WHERE a.is_active = TRUE
				  AND a.is_asset = FALSE
				  AND (
				      LOWER(a.name) ILIKE $1
				      OR LOWER($2) LIKE '%' || LOWER(SPLIT_PART(a.name, ' ', 1)) || '%'
				      OR (i.name IS NOT NULL AND LOWER(i.name) ILIKE $1)
				      OR (dp.payment_match_pattern IS NOT NULL
				          AND TRIM(dp.payment_match_pattern) <> ''
				          AND LOWER($2) LIKE '%' || LOWER(dp.payment_match_pattern) || '%')
				  )
				ORDER BY (a.account_type = 'mortgage') DESC, a.id ASC
				LIMIT 1
			`, "%"+providerName+"%", providerName)
		}
		if debtAcct == nil && (loanType == "mortgage" || strings.Contains(strings.ToLower(providerName), "mortgage")) {
			debtAcct, _ = queryRowMap(ctx, d.db, `
				SELECT * FROM fin.accounts
				WHERE is_active = TRUE AND is_asset = FALSE AND account_type = 'mortgage'
				ORDER BY id ASC LIMIT 1
			`)
		}

		if debtAcct != nil {
			aid := toInt64(debtAcct["id"])
			prevBal := math.Abs(round2(toFloat(debtAcct["current_balance"])))
			newBal := prevBal
			if principalBal != nil {
				newBal = round2(math.Abs(*principalBal))
			}

			var aprDec *float64
			if aprRaw != nil && *aprRaw > 0 {
				v := *aprRaw
				if v > 1.0 {
					v = v / 100.0
				}
				v = round4(v)
				aprDec = &v
			}

			existingDP, _ := queryRowMap(ctx, d.db, `SELECT * FROM fin.debt_profiles WHERE account_id = $1`, aid)

			effAPR := toFloat(debtAcct["interest_rate"])
			if existingDP != nil && existingDP["apr"] != nil {
				effAPR = toFloat(existingDP["apr"])
			}
			if aprDec != nil {
				effAPR = *aprDec
			}

			effSched := 0.0
			if existingDP != nil {
				effSched = round2(toFloat(existingDP["scheduled_payment"]))
			}
			if totalAmt > 0 {
				effSched = totalAmt
			}

			effEscrow := 0.0
			if monthlyEscrow != nil {
				effEscrow = math.Max(0, round2(*monthlyEscrow))
			} else if propTaxMo != nil || insMo != nil {
				pt, ins := 0.0, 0.0
				if propTaxMo != nil {
					pt = math.Max(0, *propTaxMo)
				}
				if insMo != nil {
					ins = math.Max(0, *insMo)
				}
				effEscrow = round2(pt + ins)
			} else if existingDP != nil {
				effEscrow = round2(toFloat(existingDP["escrow_monthly"]))
			}

			effPMI := 0.0
			if monthlyPMI != nil {
				effPMI = math.Max(0, round2(*monthlyPMI))
			} else if existingDP != nil {
				effPMI = round2(toFloat(existingDP["pmi_monthly"]))
			}

			effPropTax := 0.0
			if propTaxMo != nil {
				effPropTax = math.Max(0, round2(*propTaxMo))
			} else if existingDP != nil {
				effPropTax = round2(toFloat(existingDP["property_tax_monthly"]))
			}

			effIns := 0.0
			if insMo != nil {
				effIns = math.Max(0, round2(*insMo))
			} else if existingDP != nil {
				effIns = round2(toFloat(existingDP["insurance_monthly"]))
			}

			var effEscrowBal any
			if escrowBal != nil {
				effEscrowBal = round2(*escrowBal)
			} else if existingDP != nil && existingDP["escrow_balance"] != nil {
				effEscrowBal = round2(toFloat(existingDP["escrow_balance"]))
			}

			var effPayoff any = payoffDt
			if effPayoff == nil && existingDP != nil && existingDP["payoff_date"] != nil {
				effPayoff = parseOptionalDateAny(existingDP["payoff_date"])
			}

			effPattern := strings.Fields(providerName)[0]
			if existingDP != nil && strings.TrimSpace(toString(existingDP["payment_match_pattern"])) != "" {
				effPattern = strings.TrimSpace(toString(existingDP["payment_match_pattern"]))
			}

			effTaxCat := "none"
			if existingDP != nil && toString(existingDP["tax_interest_category"]) != "" && toString(existingDP["tax_interest_category"]) != "none" {
				effTaxCat = toString(existingDP["tax_interest_category"])
			} else if loanType == "mortgage" || toString(debtAcct["account_type"]) == "mortgage" {
				effTaxCat = "mortgage_1098"
			} else if loanType == "student_loan" {
				effTaxCat = "student_loan_1098e"
			}

			effAmortDate := stmtDate
			if existingDP != nil && existingDP["last_amortized_date"] != nil {
				prevD := parseDateOrToday(toString(existingDP["last_amortized_date"]))
				if prevD.After(effAmortDate) {
					effAmortDate = prevD
				}
			}

			existingNotes := ""
			if existingDP != nil {
				existingNotes = toString(existingDP["notes"])
			}

			_, _ = d.db.Exec(ctx, `
				UPDATE fin.accounts
				SET current_balance = $1,
					interest_rate = COALESCE($2, interest_rate),
					updated_at = NOW()
				WHERE id = $3
			`, newBal, aprDec, aid)

			_, _ = d.db.Exec(ctx, `
				INSERT INTO fin.debt_profiles (
					account_id, apr, scheduled_payment,
					escrow_monthly, pmi_monthly, escrow_balance,
					property_tax_monthly, insurance_monthly,
					payoff_date, payment_match_pattern, auto_amortize,
					last_amortized_date, last_reconciled_at,
					tax_interest_category, notes
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, TRUE, $11, NOW(), $12, $13)
				ON CONFLICT (account_id) DO UPDATE SET
					apr = EXCLUDED.apr,
					scheduled_payment = EXCLUDED.scheduled_payment,
					escrow_monthly = EXCLUDED.escrow_monthly,
					pmi_monthly = EXCLUDED.pmi_monthly,
					escrow_balance = COALESCE(EXCLUDED.escrow_balance, fin.debt_profiles.escrow_balance),
					property_tax_monthly = EXCLUDED.property_tax_monthly,
					insurance_monthly = EXCLUDED.insurance_monthly,
					payoff_date = COALESCE(EXCLUDED.payoff_date, fin.debt_profiles.payoff_date),
					payment_match_pattern = EXCLUDED.payment_match_pattern,
					auto_amortize = TRUE,
					last_amortized_date = GREATEST(
						COALESCE(fin.debt_profiles.last_amortized_date, '1900-01-01'::date),
						EXCLUDED.last_amortized_date
					),
					last_reconciled_at = NOW(),
					tax_interest_category = EXCLUDED.tax_interest_category,
					updated_at = NOW()
			`, aid, effAPR, effSched, effEscrow, effPMI, effEscrowBal, effPropTax, effIns, effPayoff, effPattern, effAmortDate, effTaxCat, existingNotes)

			var payAmtArg any
			if totalAmt > 0 {
				payAmtArg = totalAmt
			}
			prinPaid := round2(prevBal - newBal)
			if monthlyPrincipal != nil {
				prinPaid = round2(*monthlyPrincipal)
			}
			var intPaidArg any
			if monthlyInterest != nil {
				intPaidArg = round2(*monthlyInterest)
			}
			var escPaidArg any
			if round2(effEscrow+effPMI) > 0 {
				escPaidArg = round2(effEscrow + effPMI)
			}

			_, _ = d.db.Exec(ctx, `
				INSERT INTO fin.debt_reconciliations (
					account_id, reconcile_date, kind, previous_balance, new_balance,
					payment_amount, principal_paid, interest_paid, escrow_paid, notes
				)
				VALUES ($1, $2, 'statement_upload', $3, $4, $5, $6, $7, $8, $9)
			`, aid, stmtDate, prevBal, newBal, payAmtArg, prinPaid, intPaidArg, escPaidArg,
				fmt.Sprintf("Reconciled from %s PITI statement (#%d)", providerName, stmtID))

			_, _ = d.db.Exec(ctx, `
				INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
				VALUES ($1, $2, $3, 'manual')
				ON CONFLICT (account_id, snapshot_date)
				DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
			`, aid, stmtDate, newBal)

			reconciledDebt = map[string]any{
				"account_id":       aid,
				"account_name":     toString(debtAcct["name"]),
				"previous_balance": prevBal,
				"new_balance":      newBal,
				"escrow_monthly":   effEscrow,
				"pmi_monthly":      effPMI,
			}
		}
	}

	return "fin.bill_statements", stmtID, stmt, map[string]any{
		"recurring_bill_id": recurringBillID,
		"reconciled_debt":   reconciledDebt,
	}, nil
}

func (d *Domain) runAssetValuation(ctx context.Context, accountID int64) (map[string]any, error) {
	asset, err := queryRowMap(ctx, d.db, `
		SELECT a.id, a.code, a.name, a.account_type, a.current_balance,
		       p.asset_class, p.address, p.zip_code, p.bedrooms, p.bathrooms, p.sqft,
		       p.vin, p.year, p.make, p.model, p.trim, p.mileage, p.condition, p.notes
		FROM fin.accounts a
		LEFT JOIN fin.asset_profiles p ON p.account_id = a.id
		WHERE a.id = $1
	`, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("Asset account %d not found.", accountID)
		}
		return nil, err
	}

	assetClass := firstNonEmpty(toString(asset["asset_class"]), toString(asset["account_type"]), "other")
	prevBalance := round2(toFloat(asset["current_balance"]))

	details := map[string]any{
		"account_name":           asset["name"],
		"asset_class":            assetClass,
		"current_recorded_value": prevBalance,
		"address":                toString(asset["address"]),
		"zip_code":               toString(asset["zip_code"]),
		"bedrooms":               asset["bedrooms"],
		"bathrooms":              asset["bathrooms"],
		"sqft":                   asset["sqft"],
		"vin":                    toString(asset["vin"]),
		"year":                   asset["year"],
		"make":                   toString(asset["make"]),
		"model":                  toString(asset["model"]),
		"trim":                   toString(asset["trim"]),
		"mileage":                asset["mileage"],
		"condition":              firstNonEmpty(toString(asset["condition"]), "good"),
		"notes":                  toString(asset["notes"]),
	}
	detailsBytes, _ := json.MarshalIndent(details, "", "  ")

	prompt := "Estimate the current fair market value (USD) for this household asset using Google Search " +
		"(KBB, Edmunds, JD Power, RVTrader, Zillow, Redfin, Realtor.com, or comparable local listings as appropriate for the asset class).\n\n" +
		"Asset details:\n" + string(detailsBytes) + "\n\n" +
		`Respond with ONLY a JSON object (no extra prose) matching:` + "\n" +
		`{"estimated_value": 0, "low_value": 0, "high_value": 0, "summary": "2-3 sentence rationale citing comps/ranges"}`

	parsed, rawText, citations, _, err := d.callGeminiRaw(
		ctx,
		"You are a conservative asset valuation analyst. Return valid JSON only.",
		[]map[string]any{{"text": prompt}},
		true,  // Google Search grounding enabled
		false, // responseMimeType omitted when tools/google_search is used
		75*time.Second,
	)
	if err != nil {
		return nil, err
	}
	if parsed == nil {
		return nil, errors.New("Gemini valuation response did not contain valid JSON.")
	}

	estVal := round2(toFloat(parsed["estimated_value"]))
	if estVal <= 0 {
		return nil, errors.New("Gemini returned a non-positive valuation estimate.")
	}
	lowVal := parseOptionalFloatPtr(parsed["low_value"])
	highVal := parseOptionalFloatPtr(parsed["high_value"])
	summary := truncateStr(firstNonEmpty(strings.TrimSpace(toString(parsed["summary"])), strings.TrimSpace(rawText)), 1500)

	// ±15% sanity guardrail vs previous current_balance
	var pctChange float64
	exceedsGuardrail := false
	if prevBalance > 0 {
		pctChange = math.Abs(estVal-prevBalance) / prevBalance
		exceedsGuardrail = pctChange > 0.15
	}
	valStatus := "applied"
	if exceedsGuardrail {
		valStatus = "needs_review"
	}

	citBytes, _ := json.Marshal(citations)
	valuation, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.asset_valuations (
			account_id, valuation_date, estimated_value, low_value, high_value,
			source, status, summary, citations
		)
		VALUES ($1, CURRENT_DATE, $2, $3, $4, 'gemini_search', $5, $6, $7::jsonb)
		RETURNING *
	`, accountID, estVal, lowVal, highVal, valStatus, summary, string(citBytes))
	if err != nil {
		return nil, err
	}

	if valStatus == "applied" {
		_, _ = d.db.Exec(ctx, `UPDATE fin.accounts SET current_balance = $1, updated_at = NOW() WHERE id = $2`, estVal, accountID)
		_, _ = d.db.Exec(ctx, `
			INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
			VALUES ($1, CURRENT_DATE, $2, 'gemini_valuation')
			ON CONFLICT (account_id, snapshot_date) DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
		`, accountID, estVal)
	} else {
		signedPct := ((estVal - prevBalance) / prevBalance) * 100.0
		metaBytes, _ := json.Marshal(map[string]any{
			"account_id":       accountID,
			"valuation_id":     toInt64(valuation["id"]),
			"previous_balance": prevBalance,
			"estimated_value":  estVal,
		})
		_, _ = d.db.Exec(ctx, `
			INSERT INTO ops.ai_insights (kind, severity, title, body, source, metadata)
			VALUES ('asset_valuation', 'warning', $1, $2, 'gemini_api', $3::jsonb)
		`,
			fmt.Sprintf("Valuation review needed: %s (%+.1f%%)", toString(asset["name"]), signedPct),
			fmt.Sprintf("Gemini estimated %s at $%.2f vs recorded $%.2f (exceeds ±15%% guardrail). %s",
				toString(asset["name"]), estVal, prevBalance, summary),
			string(metaBytes),
		)
	}

	_, _ = d.db.Exec(ctx, `UPDATE fin.asset_profiles SET last_valuated_at = NOW(), updated_at = NOW() WHERE account_id = $1`, accountID)

	return map[string]any{
		"ok":                  true,
		"account_id":          accountID,
		"status":              valStatus,
		"guardrail_triggered": exceedsGuardrail,
		"previous_balance":    prevBalance,
		"estimated_value":     estVal,
		"valuation":           valuation,
		"citations":           citations,
	}, nil
}

func (d *Domain) runMonthlyBudgetReview(ctx context.Context, monthStart time.Time) (map[string]any, error) {
	mStart := time.Date(monthStart.Year(), monthStart.Month(), 1, 0, 0, 0, 0, time.UTC)
	mEnd := nextMonthFirst(mStart)

	budgetLines, _ := queryRowsMaps(ctx, d.db, `
		SELECT l.name, l.item_kind, l.cut_flexibility, l.expected_amount, l.actual_amount,
		       l.is_paid, l.price_changed, l.previous_amount
		FROM fin.monthly_budget_lines l
		JOIN fin.monthly_budgets b ON b.id = l.monthly_budget_id
		WHERE b.budget_month = $1
		ORDER BY l.sort_order ASC, l.id ASC
		LIMIT 60
	`, mStart)

	recurringBills, _ := queryRowsMaps(ctx, d.db, `
		SELECT name, item_kind, cadence, cut_flexibility, expected_amount,
		       previous_expected_amount, price_review_status
		FROM fin.recurring_bills
		WHERE is_active = TRUE
		ORDER BY sort_order ASC, id ASC
	`)

	scope := d.resolveUserHouseholdScope(ctx)
	spendingByCat, _ := queryRowsMaps(ctx, d.db, `
		SELECT COALESCE(c.name, 'Uncategorized') AS category,
		       COALESCE(c.group_name, 'Other') AS group_name,
		       COUNT(*) AS tx_count,
		       ROUND(SUM(ABS(t.amount)), 2) AS total_spent
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND `+transactionsVisibleSQL("a", "$3", "$4")+`
		  AND t.is_transfer = FALSE
		  AND t.amount < 0
		  AND t.posted_date >= $1 AND t.posted_date < $2
		GROUP BY 1, 2
		ORDER BY total_spent DESC
		LIMIT 25
	`, mStart, mEnd, scope.UserID, scope.HouseholdID)

	var totalIncome float64
	if incRow, err := queryRowMap(ctx, d.db, `
		SELECT COALESCE(SUM(t.amount), 0) AS total_income
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		WHERE a.is_active = TRUE
		  AND `+transactionsVisibleSQL("a", "$3", "$4")+`
		  AND t.is_transfer = FALSE
		  AND t.amount > 0
		  AND t.posted_date >= $1 AND t.posted_date < $2
	`, mStart, mEnd, scope.UserID, scope.HouseholdID); err == nil {
		totalIncome = round2(toFloat(incRow["total_income"]))
	}

	var varBuckets, priceChanged []map[string]any
	for _, b := range recurringBills {
		if toString(b["item_kind"]) == "variable_bucket" {
			varBuckets = append(varBuckets, b)
		}
		if toString(b["price_review_status"]) == "needs_review" ||
			(b["previous_expected_amount"] != nil && toFloat(b["previous_expected_amount"]) != toFloat(b["expected_amount"])) {
			priceChanged = append(priceChanged, b)
		}
	}

	snap := map[string]any{
		"month":                 mStart.Format("2006-01"),
		"total_income_recorded": totalIncome,
		"monthly_budget_lines":  budgetLines,
		"variable_buckets":      varBuckets,
		"price_changed_bills":   priceChanged,
		"spending_by_category":  spendingByCat,
	}
	snapBytes, _ := json.Marshal(snap)

	prompt := "Review this household's monthly budget and spending snapshot. Focus on: " +
		"(1) bills that changed price, (2) variable buckets over/under pace, " +
		"(3) discretionary spending opportunities ('easy_to_cut' items or top discretionary categories), " +
		"and (4) 3 concrete actions for next month.\n\n" +
		"Snapshot:\n" + string(snapBytes) + "\n\n" +
		`Return JSON:` + "\n" +
		`{"title": "short headline", "severity": "info|tip|warning|alert", "body": "concise markdown summary (max 220 words)", "estimated_monthly_savings": 0.0, "highlights": ["..."], "action_items": ["..."]}`

	parsed, rawText, _, model, err := d.callGeminiRaw(
		ctx,
		"You are a concise, practical household CFP and budget coach.",
		[]map[string]any{{"text": prompt}},
		false,
		true,
		60*time.Second,
	)
	if err != nil {
		return nil, err
	}
	if parsed == nil {
		parsed = map[string]any{
			"title": fmt.Sprintf("Budget Review (%s)", mStart.Format("Jan 2006")),
			"body":  firstNonEmpty(rawText, "Review complete."),
		}
	}

	severity := strings.ToLower(strings.TrimSpace(toString(parsed["severity"])))
	if !validSeverities[severity] {
		severity = "tip"
	}
	title := truncateStr(firstNonEmpty(strings.TrimSpace(toString(parsed["title"])), fmt.Sprintf("Monthly Budget Review — %s", mStart.Format("January 2006"))), 180)
	body := firstNonEmpty(strings.TrimSpace(toString(parsed["body"])), "No significant variances detected.")
	estSavings := parseOptionalFloatPtr(parsed["estimated_monthly_savings"])

	highlights, _ := parsed["highlights"].([]any)
	actionItems, _ := parsed["action_items"].([]any)
	if highlights == nil {
		highlights = []any{}
	}
	if actionItems == nil {
		actionItems = []any{}
	}
	metaBytes, _ := json.Marshal(map[string]any{
		"month":        mStart.Format("2006-01"),
		"highlights":   highlights,
		"action_items": actionItems,
		"model":        model,
	})

	insight, err := queryRowMap(ctx, d.db, `
		INSERT INTO ops.ai_insights (kind, severity, title, body, estimated_monthly_savings, source, metadata)
		VALUES ('budget_review', $1, $2, $3, $4, 'gemini_api', $5::jsonb)
		RETURNING *
	`, severity, title, body, estSavings, string(metaBytes))
	if err != nil {
		return nil, err
	}
	return insight, nil
}

// ============================================================================
// Dual-Account Gmail Sync (Pure-Go IMAP4rev1 over TLS + Gmail OAuth 2.0)
// ============================================================================

type gmailAttachment struct {
	Filename string
	MimeType string
	DataB64  string
}

type gmailMessage struct {
	ExternalMessageID string
	Subject           string
	Sender            string
	ReceivedAt        *time.Time
	BodyText          string
	Attachments       []gmailAttachment
}

func gmailNormalizeMime(mimeType, filename string) string {
	clean := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	if clean == "image/jpg" {
		return "image/jpeg"
	}
	if allowedGmailMimes[clean] {
		return clean
	}
	if (clean == "" || clean == "application/octet-stream") && filename != "" {
		lowFn := strings.ToLower(filename)
		for ext, m := range extToUploadMime {
			if strings.HasSuffix(lowFn, ext) && allowedGmailMimes[m] {
				return m
			}
		}
	}
	return clean
}

func stripHTMLText(rawHTML string) string {
	s := reStyleScript.ReplaceAllString(rawHTML, " ")
	s = reHTMLTag.ReplaceAllString(s, "\n")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		cl := strings.TrimSpace(reMultiSpace.ReplaceAllString(ln, " "))
		if cl != "" {
			kept = append(kept, cl)
		}
	}
	return strings.TrimSpace(reMultiNL.ReplaceAllString(strings.Join(kept, "\n"), "\n\n"))
}

func parseOAuthSecret(raw string) (refreshToken, accessToken string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(s), &obj) == nil {
			return strings.TrimSpace(toString(obj["refresh_token"])), strings.TrimSpace(toString(obj["access_token"]))
		}
	}
	return s, ""
}

func decodeB64URL(s string) ([]byte, error) {
	cleaned := strings.TrimSpace(s)
	if b, err := base64.URLEncoding.DecodeString(cleaned); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(cleaned, "="))
}

func quoteIMAPString(s string) string {
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

// Minimal RFC 3501 IMAP4rev1 over TLS client for Gmail read-only label sync.
type imapClient struct {
	conn net.Conn
	r    *bufio.Reader
	seq  int
}

func dialGmailIMAP(timeout time.Duration) (*imapClient, error) {
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := tls.DialWithDialer(dialer, "tcp", fmt.Sprintf("%s:%d", gmailIMAPHost, gmailIMAPPort), &tls.Config{
		ServerName: gmailIMAPHost,
		MinVersion: tls.VersionTLS12,
	})
	if err != nil {
		return nil, fmt.Errorf("IMAP connect failed: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	c := &imapClient{conn: conn, r: bufio.NewReaderSize(conn, 64*1024)}
	line, err := c.readLine()
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("IMAP greeting failed: %w", err)
	}
	if !strings.HasPrefix(line, "* OK") {
		_ = conn.Close()
		return nil, fmt.Errorf("IMAP unexpected greeting: %s", line)
	}
	return c, nil
}

func (c *imapClient) Close() {
	_, _ = fmt.Fprintf(c.conn, "Z999 LOGOUT\r\n")
	_ = c.conn.Close()
}

func (c *imapClient) readLine() (string, error) {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (c *imapClient) cmd(command string) ([]string, [][]byte, error) {
	c.seq++
	tag := fmt.Sprintf("A%04d", c.seq)
	if _, err := fmt.Fprintf(c.conn, "%s %s\r\n", tag, command); err != nil {
		return nil, nil, err
	}
	var lines []string
	var literals [][]byte
	for {
		line, err := c.readLine()
		if err != nil {
			return lines, literals, err
		}
		if strings.HasPrefix(line, tag+" ") {
			rest := strings.TrimPrefix(line, tag+" ")
			if strings.HasPrefix(strings.ToUpper(rest), "OK") {
				return lines, literals, nil
			}
			return lines, literals, errors.New(rest)
		}
		lines = append(lines, line)
		if m := reIMAPLiteral.FindStringSubmatch(line); len(m) == 2 {
			n, _ := strconv.Atoi(m[1])
			if n > 0 && n <= 25*1024*1024 {
				buf := make([]byte, n)
				if _, err := io.ReadFull(c.r, buf); err != nil {
					return lines, literals, err
				}
				literals = append(literals, buf)
				// Consume trailing line after literal (usually ")")
				if trail, err := c.readLine(); err == nil {
					lines = append(lines, trail)
				}
			}
		}
	}
}

func imapTestLogin(emailAddr, appPassword, gmailLabel string) map[string]any {
	label := firstNonEmpty(strings.TrimSpace(gmailLabel), "Budget")
	c, err := dialGmailIMAP(20 * time.Second)
	if err != nil {
		return map[string]any{"ok": false, "auth_mode": "imap_app_password", "detail": err.Error(), "message_count": nil}
	}
	defer c.Close()

	if _, _, err := c.cmd("LOGIN " + quoteIMAPString(emailAddr) + " " + quoteIMAPString(appPassword)); err != nil {
		return map[string]any{"ok": false, "auth_mode": "imap_app_password", "detail": "IMAP login failed: " + err.Error(), "message_count": nil}
	}
	lines, _, err := c.cmd("EXAMINE " + quoteIMAPString(label))
	if err != nil {
		return map[string]any{
			"ok":            false,
			"auth_mode":     "imap_app_password",
			"detail":        fmt.Sprintf("Logged in, but label '%s' could not be selected (%s).", label, err.Error()),
			"message_count": nil,
		}
	}
	var count *int
	for _, ln := range lines {
		if m := reIMAPExists.FindStringSubmatch(ln); len(m) == 2 {
			if n, convErr := strconv.Atoi(m[1]); convErr == nil {
				count = &n
			}
		}
	}
	return map[string]any{
		"ok":            true,
		"auth_mode":     "imap_app_password",
		"detail":        fmt.Sprintf("Connected to %s and verified label '%s'.", emailAddr, label),
		"message_count": count,
	}
}

func imapFetchUnseen(emailAddr, appPassword, gmailLabel string, existingIDs map[string]bool, limit int) ([]gmailMessage, error) {
	label := firstNonEmpty(strings.TrimSpace(gmailLabel), "Budget")
	c, err := dialGmailIMAP(30 * time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	if _, _, err := c.cmd("LOGIN " + quoteIMAPString(emailAddr) + " " + quoteIMAPString(appPassword)); err != nil {
		return nil, fmt.Errorf("IMAP login failed: %w", err)
	}
	if _, _, err := c.cmd("EXAMINE " + quoteIMAPString(label)); err != nil {
		return nil, fmt.Errorf("IMAP label '%s' not found or inaccessible: %w", label, err)
	}
	searchLines, _, err := c.cmd("UID SEARCH ALL")
	if err != nil {
		return nil, fmt.Errorf("IMAP UID SEARCH failed: %w", err)
	}

	var uids []string
	for _, ln := range searchLines {
		if strings.HasPrefix(strings.ToUpper(ln), "* SEARCH") {
			rest := strings.TrimSpace(ln[len("* SEARCH"):])
			if rest != "" {
				uids = append(uids, strings.Fields(rest)...)
			}
		}
	}
	if len(uids) > limit {
		uids = uids[len(uids)-limit:]
	}

	results := make([]gmailMessage, 0)
	for _, uidStr := range uids {
		uidKey := fmt.Sprintf("imap:%s:%s", label, uidStr)
		if existingIDs[uidKey] || existingIDs[uidStr] {
			continue
		}
		_ = c.conn.SetDeadline(time.Now().Add(30 * time.Second))
		_, literals, err := c.cmd(fmt.Sprintf("UID FETCH %s (RFC822)", uidStr))
		if err != nil || len(literals) == 0 {
			continue
		}
		rawBytes := literals[0]
		for _, lit := range literals[1:] {
			if len(lit) > len(rawBytes) {
				rawBytes = lit
			}
		}
		results = append(results, parseRFC822Message(uidKey, rawBytes))
	}
	return results, nil
}

func decodeMIMEHeader(raw string) string {
	dec := new(mime.WordDecoder)
	out, err := dec.DecodeHeader(raw)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	return strings.TrimSpace(out)
}

func decodeTransferBody(r io.Reader, cte string) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		raw, err := io.ReadAll(io.LimitReader(r, maxIntakeUploadBytes*2))
		if err != nil {
			return nil, err
		}
		cleaned := reMultiWS.ReplaceAllString(string(raw), "")
		if b, err := base64.StdEncoding.DecodeString(cleaned); err == nil {
			return b, nil
		}
		return base64.RawStdEncoding.DecodeString(strings.TrimRight(cleaned, "="))
	case "quoted-printable":
		return io.ReadAll(io.LimitReader(quotedprintable.NewReader(r), maxIntakeUploadBytes+1))
	default:
		return io.ReadAll(io.LimitReader(r, maxIntakeUploadBytes+1))
	}
}

func parseRFC822Message(uidKey string, raw []byte) gmailMessage {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return gmailMessage{
			ExternalMessageID: uidKey,
			BodyText:          truncateStr(string(raw), 30000),
		}
	}
	subject := decodeMIMEHeader(msg.Header.Get("Subject"))
	sender := decodeMIMEHeader(msg.Header.Get("From"))
	var receivedAt *time.Time
	if dt, err := msg.Header.Date(); err == nil {
		u := dt.UTC()
		receivedAt = &u
	}

	var plainParts []string
	var htmlParts []string
	var attachments []gmailAttachment

	var walkPart func(ctHeader, dispHeader, cteHeader string, body io.Reader, depth int)
	walkPart = func(ctHeader, dispHeader, cteHeader string, body io.Reader, depth int) {
		if depth > 8 {
			return
		}
		mediaType, params, err := mime.ParseMediaType(ctHeader)
		if err != nil {
			mediaType = "text/plain"
		}
		mediaType = strings.ToLower(strings.TrimSpace(mediaType))

		if strings.HasPrefix(mediaType, "multipart/") {
			boundary := params["boundary"]
			if boundary == "" {
				return
			}
			mr := multipart.NewReader(body, boundary)
			for {
				p, err := mr.NextPart()
				if err != nil {
					break
				}
				walkPart(
					p.Header.Get("Content-Type"),
					p.Header.Get("Content-Disposition"),
					p.Header.Get("Content-Transfer-Encoding"),
					p,
					depth+1,
				)
				_ = p.Close()
			}
			return
		}

		dispType, dispParams, _ := mime.ParseMediaType(dispHeader)
		dispType = strings.ToLower(strings.TrimSpace(dispType))
		filename := decodeMIMEHeader(firstNonEmpty(dispParams["filename"], params["name"]))
		normMime := gmailNormalizeMime(mediaType, filename)

		data, err := decodeTransferBody(body, cteHeader)
		if err != nil || len(data) == 0 {
			return
		}

		if allowedGmailMimes[normMime] {
			if len(data) <= maxIntakeUploadBytes {
				fn := filename
				if fn == "" {
					parts := strings.Split(normMime, "/")
					ext := "bin"
					if len(parts) == 2 {
						ext = parts[1]
					}
					fn = "attachment." + ext
				}
				attachments = append(attachments, gmailAttachment{
					Filename: fn,
					MimeType: normMime,
					DataB64:  base64.StdEncoding.EncodeToString(data),
				})
			}
		} else if dispType != "attachment" && mediaType == "text/plain" {
			if s := strings.TrimSpace(string(data)); s != "" {
				plainParts = append(plainParts, s)
			}
		} else if dispType != "attachment" && mediaType == "text/html" {
			if s := strings.TrimSpace(string(data)); s != "" {
				htmlParts = append(htmlParts, s)
			}
		}
	}

	walkPart(
		msg.Header.Get("Content-Type"),
		msg.Header.Get("Content-Disposition"),
		msg.Header.Get("Content-Transfer-Encoding"),
		msg.Body,
		0,
	)

	bodyText := strings.TrimSpace(strings.Join(plainParts, "\n\n"))
	if bodyText == "" && len(htmlParts) > 0 {
		bodyText = stripHTMLText(strings.Join(htmlParts, "\n\n"))
	}

	return gmailMessage{
		ExternalMessageID: uidKey,
		Subject:           subject,
		Sender:            sender,
		ReceivedAt:        receivedAt,
		BodyText:          truncateStr(bodyText, 30000),
		Attachments:       attachments,
	}
}

func (d *Domain) refreshGoogleAccessToken(ctx context.Context, refreshToken string) (string, error) {
	if d.cfg == nil || d.cfg.GoogleClientID == "" || d.cfg.GoogleClientSecret == "" {
		return "", errors.New("GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET must be set for Gmail OAuth.")
	}
	form := url.Values{
		"client_id":     {d.cfg.GoogleClientID},
		"client_secret": {d.cfg.GoogleClientSecret},
		"refresh_token": {refreshToken},
		"grant_type":    {"refresh_token"},
	}
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, googleOAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("Gmail OAuth token refresh failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)

	if resp.StatusCode >= 400 {
		errMsg := firstNonEmpty(toString(parsed["error_description"]), toString(parsed["error"]), fmt.Sprintf("HTTP %d", resp.StatusCode))
		return "", fmt.Errorf("Gmail OAuth token refresh failed: %s", errMsg)
	}
	tok := strings.TrimSpace(toString(parsed["access_token"]))
	if tok == "" {
		return "", errors.New("Google OAuth token endpoint did not return an access_token.")
	}
	return tok, nil
}

func (d *Domain) walkGmailOAuthParts(
	ctx context.Context,
	accessToken, msgID string,
	part map[string]any,
	plainParts, htmlParts *[]string,
	attachments *[]gmailAttachment,
) {
	mimeType := strings.ToLower(strings.TrimSpace(toString(part["mimeType"])))
	filename := strings.TrimSpace(toString(part["filename"]))
	body, _ := part["body"].(map[string]any)
	normMime := gmailNormalizeMime(mimeType, filename)

	if allowedGmailMimes[normMime] && body != nil {
		size := toInt64(body["size"])
		if size <= maxIntakeUploadBytes {
			rawB64URL := strings.TrimSpace(toString(body["data"]))
			attID := strings.TrimSpace(toString(body["attachmentId"]))
			if rawB64URL == "" && attID != "" {
				attURL := fmt.Sprintf("%s/messages/%s/attachments/%s", gmailAPIBase, url.PathEscape(msgID), url.PathEscape(attID))
				if attJSON, status, err := d.gmailAPIGet(ctx, accessToken, attURL); err == nil && status == 200 {
					rawB64URL = strings.TrimSpace(toString(attJSON["data"]))
				}
			}
			if rawB64URL != "" {
				if rawBytes, err := decodeB64URL(rawB64URL); err == nil && len(rawBytes) <= maxIntakeUploadBytes {
					fn := filename
					if fn == "" {
						parts := strings.Split(normMime, "/")
						ext := "bin"
						if len(parts) == 2 {
							ext = parts[1]
						}
						fn = "attachment." + ext
					}
					*attachments = append(*attachments, gmailAttachment{
						Filename: fn,
						MimeType: normMime,
						DataB64:  base64.StdEncoding.EncodeToString(rawBytes),
					})
				}
			}
		}
	} else if mimeType == "text/plain" && body != nil && toString(body["data"]) != "" {
		if b, err := decodeB64URL(toString(body["data"])); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				*plainParts = append(*plainParts, s)
			}
		}
	} else if mimeType == "text/html" && body != nil && toString(body["data"]) != "" {
		if b, err := decodeB64URL(toString(body["data"])); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				*htmlParts = append(*htmlParts, s)
			}
		}
	}

	if subparts, ok := part["parts"].([]any); ok {
		for _, sub := range subparts {
			if sm, ok := sub.(map[string]any); ok {
				d.walkGmailOAuthParts(ctx, accessToken, msgID, sm, plainParts, htmlParts, attachments)
			}
		}
	}
}

func (d *Domain) gmailAPIGet(ctx context.Context, accessToken, targetURL string) (map[string]any, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 24<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return out, resp.StatusCode, nil
}

func (d *Domain) oauthFetchUnseen(ctx context.Context, secretVal, gmailLabel, searchQuery string, existingIDs map[string]bool, limit int) ([]gmailMessage, error) {
	refreshTok, fallbackAccess := parseOAuthSecret(secretVal)
	if refreshTok == "" && fallbackAccess == "" {
		return nil, errors.New("Gmail OAuth credentials are empty.")
	}
	accessToken := fallbackAccess
	if refreshTok != "" {
		var err error
		accessToken, err = d.refreshGoogleAccessToken(ctx, refreshTok)
		if err != nil {
			return nil, err
		}
	}

	label := firstNonEmpty(strings.TrimSpace(gmailLabel), "Budget")
	labelToken := "label:" + label
	if strings.Contains(label, " ") {
		labelToken = fmt.Sprintf(`label:"%s"`, label)
	}
	query := strings.TrimSpace(labelToken + " " + strings.TrimSpace(searchQuery))

	listURL := fmt.Sprintf("%s/messages?q=%s&maxResults=%d", gmailAPIBase, url.QueryEscape(query), limit)
	listResp, status, err := d.gmailAPIGet(ctx, accessToken, listURL)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("Gmail API messages.list failed (HTTP %d).", status)
	}

	refs, _ := listResp["messages"].([]any)
	results := make([]gmailMessage, 0)
	for _, refRaw := range refs {
		ref, ok := refRaw.(map[string]any)
		if !ok {
			continue
		}
		msgID := strings.TrimSpace(toString(ref["id"]))
		if msgID == "" || existingIDs[msgID] {
			continue
		}
		msgURL := fmt.Sprintf("%s/messages/%s?format=full", gmailAPIBase, url.PathEscape(msgID))
		msgJSON, mStatus, err := d.gmailAPIGet(ctx, accessToken, msgURL)
		if err != nil || mStatus >= 400 {
			continue
		}
		payload, _ := msgJSON["payload"].(map[string]any)
		hdrs := make(map[string]string)
		if rawHdrs, ok := payload["headers"].([]any); ok {
			for _, h := range rawHdrs {
				if hm, ok := h.(map[string]any); ok {
					hdrs[strings.ToLower(toString(hm["name"]))] = toString(hm["value"])
				}
			}
		}
		var receivedAt *time.Time
		if dt, err := mail.ParseDate(hdrs["date"]); err == nil {
			u := dt.UTC()
			receivedAt = &u
		}

		var plainParts, htmlParts []string
		var attachments []gmailAttachment
		d.walkGmailOAuthParts(ctx, accessToken, msgID, payload, &plainParts, &htmlParts, &attachments)

		bodyText := strings.TrimSpace(strings.Join(plainParts, "\n\n"))
		if bodyText == "" && len(htmlParts) > 0 {
			bodyText = stripHTMLText(strings.Join(htmlParts, "\n\n"))
		}

		results = append(results, gmailMessage{
			ExternalMessageID: msgID,
			Subject:           strings.TrimSpace(hdrs["subject"]),
			Sender:            strings.TrimSpace(hdrs["from"]),
			ReceivedAt:        receivedAt,
			BodyText:          truncateStr(bodyText, 30000),
			Attachments:       attachments,
		})
	}
	return results, nil
}

func (d *Domain) syncGmailConnections(ctx context.Context, slot *int) (map[string]any, error) {
	var connections []map[string]any
	var err error
	if slot != nil {
		connections, err = queryRowsMaps(ctx, d.db, `
			SELECT * FROM ops.gmail_connections
			WHERE is_enabled = TRUE AND account_slot = $1
			ORDER BY account_slot ASC
		`, *slot)
	} else {
		connections, err = queryRowsMaps(ctx, d.db, `
			SELECT * FROM ops.gmail_connections
			WHERE is_enabled = TRUE
			ORDER BY account_slot ASC
		`)
	}
	if err != nil {
		return nil, err
	}

	totalMessages := 0
	createdDocIDs := make([]int64, 0)
	slotSummaries := make([]map[string]any, 0, len(connections))
	allOK := true

	for _, c := range connections {
		connID := toInt64(c["id"])
		accSlot := int(toInt64(c["account_slot"]))
		emailAddr := strings.TrimSpace(toString(c["email_address"]))
		authMode := firstNonEmpty(strings.TrimSpace(toString(c["auth_mode"])), "imap_app_password")
		gmailLabel := firstNonEmpty(strings.TrimSpace(toString(c["gmail_label"])), "Budget")
		searchQuery := strings.TrimSpace(toString(c["search_query"]))

		slotErr := func(e error) {
			allOK = false
			errMsg := truncateStr(e.Error(), 500)
			d.logger.Warn("gmail sync failed", "slot", accSlot, "email", emailAddr, "err", errMsg)
			_, _ = d.db.Exec(ctx, `UPDATE ops.gmail_connections SET last_error = $1, updated_at = NOW() WHERE id = $2`, errMsg, connID)
			slotSummaries = append(slotSummaries, map[string]any{
				"slot":              accSlot,
				"email_address":     emailAddr,
				"auth_mode":         authMode,
				"ok":                false,
				"error":             errMsg,
				"messages_ingested": 0,
				"documents_created": 0,
				"document_ids":      []int64{},
			})
		}

		secretVal := strings.TrimSpace(DecryptSecret(toString(c["credentials_encrypted"]), d.secretKey, true))
		if secretVal == "" {
			slotErr(errors.New("No credentials stored for this Gmail slot."))
			continue
		}

		existingRows, _ := queryRowsMaps(ctx, d.db, `SELECT external_message_id FROM ops.gmail_ingested_messages WHERE connection_id = $1`, connID)
		existingIDs := make(map[string]bool, len(existingRows))
		for _, r := range existingRows {
			existingIDs[toString(r["external_message_id"])] = true
		}

		var fetched []gmailMessage
		var fetchErr error
		switch authMode {
		case "imap_app_password":
			fetched, fetchErr = imapFetchUnseen(emailAddr, secretVal, gmailLabel, existingIDs, maxGmailMessagesPerSync)
		case "gmail_oauth":
			fetched, fetchErr = d.oauthFetchUnseen(ctx, secretVal, gmailLabel, searchQuery, existingIDs, maxGmailMessagesPerSync)
		default:
			fetchErr = fmt.Errorf("Unsupported Gmail auth_mode: %q", authMode)
		}
		if fetchErr != nil {
			slotErr(fetchErr)
			continue
		}

		slotDocs := make([]int64, 0)
		for _, msg := range fetched {
			dateStr := ""
			if msg.ReceivedAt != nil {
				dateStr = msg.ReceivedAt.UTC().Format(time.RFC3339)
			}
			contextText := truncateStr(strings.TrimSpace(fmt.Sprintf(
				"Email Account: %s\nFrom: %s\nSubject: %s\nDate: %s\n\n%s",
				emailAddr, msg.Sender, msg.Subject, dateStr, msg.BodyText,
			)), 35000)

			var primaryDocID *int64
			if len(msg.Attachments) > 0 {
				for _, att := range msg.Attachments {
					var docID int64
					if err := d.db.QueryRow(ctx, `
						INSERT INTO ops.intake_documents (
							source, hint_type, filename, mime_type,
							file_bytes_b64, raw_text, status
						)
						VALUES ('gmail', 'auto', $1, $2, $3, $4, 'queued')
						RETURNING id
					`, truncateStr(att.Filename, 200), att.MimeType, att.DataB64, contextText).Scan(&docID); err == nil {
						if primaryDocID == nil {
							idCopy := docID
							primaryDocID = &idCopy
						}
						slotDocs = append(slotDocs, docID)
						createdDocIDs = append(createdDocIDs, docID)
					}
				}
			} else {
				safeName := truncateStr(firstNonEmpty(strings.TrimSpace(msg.Subject), "gmail-message"), 120) + ".txt"
				var docID int64
				if err := d.db.QueryRow(ctx, `
					INSERT INTO ops.intake_documents (
						source, hint_type, filename, mime_type,
						file_bytes_b64, raw_text, status
					)
					VALUES ('gmail', 'auto', $1, 'text/plain', '', $2, 'queued')
					RETURNING id
				`, safeName, contextText).Scan(&docID); err == nil {
					idCopy := docID
					primaryDocID = &idCopy
					slotDocs = append(slotDocs, docID)
					createdDocIDs = append(createdDocIDs, docID)
				}
			}

			_, _ = d.db.Exec(ctx, `
				INSERT INTO ops.gmail_ingested_messages (
					connection_id, external_message_id, subject, sender,
					received_at, intake_document_id, status
				)
				VALUES ($1, $2, $3, $4, $5, $6, 'ingested')
				ON CONFLICT (connection_id, external_message_id) DO NOTHING
			`, connID, msg.ExternalMessageID, truncateStr(msg.Subject, 300), truncateStr(msg.Sender, 200), msg.ReceivedAt, primaryDocID)
		}

		_, _ = d.db.Exec(ctx, `UPDATE ops.gmail_connections SET last_synced_at = NOW(), last_error = '', updated_at = NOW() WHERE id = $1`, connID)
		totalMessages += len(fetched)
		slotSummaries = append(slotSummaries, map[string]any{
			"slot":              accSlot,
			"email_address":     emailAddr,
			"auth_mode":         authMode,
			"ok":                true,
			"messages_ingested": len(fetched),
			"documents_created": len(slotDocs),
			"document_ids":      slotDocs,
		})
	}

	return map[string]any{
		"ok":                   allOK,
		"connections_checked":  len(connections),
		"messages_ingested":    totalMessages,
		"documents_created":    len(createdDocIDs),
		"created_document_ids": createdDocIDs,
		"slots":                slotSummaries,
	}, nil
}

func (d *Domain) testGmailConnection(ctx context.Context, emailAddr, authMode, secretVal, gmailLabel string) map[string]any {
	cleanEmail := strings.TrimSpace(emailAddr)
	cleanMode := firstNonEmpty(strings.TrimSpace(authMode), "imap_app_password")
	cleanSecret := strings.TrimSpace(secretVal)
	label := firstNonEmpty(strings.TrimSpace(gmailLabel), "Budget")

	if cleanEmail == "" {
		return map[string]any{"ok": false, "auth_mode": cleanMode, "detail": "Email address is required.", "message_count": nil}
	}
	if cleanSecret == "" {
		return map[string]any{"ok": false, "auth_mode": cleanMode, "detail": "Credential secret is empty.", "message_count": nil}
	}

	switch cleanMode {
	case "imap_app_password":
		return imapTestLogin(cleanEmail, cleanSecret, label)
	case "gmail_oauth":
		refreshTok, fallbackAccess := parseOAuthSecret(cleanSecret)
		accessToken := fallbackAccess
		if refreshTok != "" {
			tok, err := d.refreshGoogleAccessToken(ctx, refreshTok)
			if err != nil {
				return map[string]any{"ok": false, "auth_mode": cleanMode, "detail": truncateStr(err.Error(), 400), "message_count": nil}
			}
			accessToken = tok
		}
		if accessToken == "" {
			return map[string]any{"ok": false, "auth_mode": cleanMode, "detail": "Missing refresh_token or access_token.", "message_count": nil}
		}
		labelToken := "label:" + label
		if strings.Contains(label, " ") {
			labelToken = fmt.Sprintf(`label:"%s"`, label)
		}
		u := fmt.Sprintf("%s/messages?q=%s&maxResults=1", gmailAPIBase, url.QueryEscape(labelToken))
		res, status, err := d.gmailAPIGet(ctx, accessToken, u)
		if err != nil {
			return map[string]any{"ok": false, "auth_mode": cleanMode, "detail": truncateStr(err.Error(), 400), "message_count": nil}
		}
		if status >= 400 {
			return map[string]any{
				"ok":            false,
				"auth_mode":     cleanMode,
				"detail":        fmt.Sprintf("OAuth token works, but Gmail API returned HTTP %d.", status),
				"message_count": nil,
			}
		}
		est := int(toInt64(res["resultSizeEstimate"]))
		return map[string]any{
			"ok":            true,
			"auth_mode":     cleanMode,
			"detail":        fmt.Sprintf("OAuth token verified for %s (label '%s').", cleanEmail, label),
			"message_count": est,
		}
	default:
		return map[string]any{
			"ok":            false,
			"auth_mode":     cleanMode,
			"detail":        fmt.Sprintf("Unsupported auth_mode '%s'.", cleanMode),
			"message_count": nil,
		}
	}
}

// ============================================================================
// HTTP Handlers: Settings, SimpleFIN, Preferences, AI, Gmail, Intake
// ============================================================================

func (d *Domain) handleGetIntegrationsStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sfURL := d.resolveAndMirrorSimpleFINURL(ctx)
	runs, err := queryRowsMaps(ctx, d.db, `
		SELECT id, provider, status, accounts_synced, transactions_added,
		       transactions_updated, bills_matched, error_message, started_at, finished_at
		FROM ops.sync_runs
		ORDER BY started_at DESC
		LIMIT 15
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	sfConnected := sfURL != ""
	if !sfConnected {
		for _, run := range runs {
			if toString(run["provider"]) == "simplefin" && toString(run["status"]) == "succeeded" {
				sfConnected = true
				break
			}
		}
	}

	var lastSync any
	if len(runs) > 0 {
		lastSync = runs[0]
	}
	pubOrigin := ""
	mcpURL := "/mcp"
	if d.cfg != nil {
		pubOrigin = d.cfg.PublicOrigin
		mcpURL = d.cfg.MCPResourceURL()
	}

	apiKey, _ := d.resolveGeminiConfig(ctx)
	aiEnabled := ai.IsConfigured(apiKey)

	writeJSON(w, http.StatusOK, map[string]any{
		"simplefin_configured": sfConnected,
		"ai_enabled":           aiEnabled,
		"gemini_configured":    aiEnabled,
		"last_sync":            lastSync,
		"sync_runs":            runs,
		"recent_sync_runs":     runs,
		"app_public_origin":    pubOrigin,
		"mcp_endpoint_url":     mcpURL,
		"mcp_url":              mcpURL,
	})
}

func (d *Domain) handleListSyncRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := queryRowsMaps(r.Context(), d.db, `
		SELECT id, provider, status, accounts_synced, transactions_added,
		       transactions_updated, bills_matched, error_message, started_at, finished_at
		FROM ops.sync_runs
		ORDER BY started_at DESC
		LIMIT 20
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": runs, "runs": runs})
}

func (d *Domain) handleClaimSimpleFIN(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SetupToken      string `json:"setup_token"`
		SyncImmediately *bool  `json:"sync_immediately"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON body.")
		return
	}
	if len(strings.TrimSpace(body.SetupToken)) < 8 {
		writeErr(w, http.StatusBadRequest, "setup_token must be at least 8 characters.")
		return
	}

	ctx := r.Context()
	accessURL, err := d.sfClaimSetupToken(ctx, body.SetupToken)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	uid := currentUserID(r)
	if err := d.setKVSetting(ctx, "simplefin_access_url", accessURL, true, uid); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	d.recordAudit(ctx, "settings.simplefin.claimed", uid, map[string]any{})

	syncImmediately := true
	if body.SyncImmediately != nil {
		syncImmediately = *body.SyncImmediately
	}
	var syncSummary map[string]any
	if syncImmediately {
		sfRes, sfErr := d.syncSimpleFINToDB(ctx, accessURL, 42)
		if sfErr != nil {
			sfRes = map[string]any{"skipped": false, "error": sfErr.Error()}
		}
		recRes, _ := d.runReconciler(ctx)
		syncSummary = map[string]any{"sync": sfRes, "reconcile": recRes}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"simplefin_configured": true,
		"sync":                 syncSummary,
	})
}

func (d *Domain) handleTriggerSimpleFINSync(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sfURL := d.resolveAndMirrorSimpleFINURL(ctx)
	if sfURL == "" {
		writeErr(w, http.StatusBadRequest, "SimpleFIN is not configured yet.")
		return
	}
	lookback := queryInt(r, "lookback_days", 42)
	if lookback < 7 {
		lookback = 7
	}
	if lookback > 90 {
		lookback = 90
	}

	var syncRes map[string]any
	if d.wasSimpleFINRecentlySynced(ctx, 30*time.Minute) && !queryBool(r, "force") {
		syncRes = map[string]any{"skipped": true, "reason": "Synced within last 30 minutes"}
	} else {
		res, err := d.syncSimpleFINToDB(ctx, sfURL, lookback)
		if err != nil {
			syncRes = map[string]any{"skipped": false, "error": err.Error()}
		} else {
			syncRes = res
		}
	}

	recRes, _ := d.runReconciler(ctx)
	gmailRes, gErr := d.syncGmailConnections(ctx, nil)
	if gErr != nil {
		gmailRes = map[string]any{"error": gErr.Error()}
	}
	intakeProcessed := d.drainQueuedIntakeDocs(ctx, 10)
	assetsValuated := d.runDueAssetValuations(ctx, 3)

	d.recordAudit(ctx, "settings.simplefin.sync", currentUserID(r), map[string]any{"lookback_days": lookback})

	writeJSON(w, http.StatusOK, map[string]any{
		"sync":             syncRes,
		"reconcile":        recRes,
		"gmail":            gmailRes,
		"intake_processed": intakeProcessed,
		"assets_valuated":  assetsValuated,
	})
}

func (d *Domain) loadPreferences(ctx context.Context) map[string]any {
	prefs := map[string]any{
		"primary_checking_account_ids": []int64{},
		"default_theme":                "warm-parchment",
		"auto_create_monthly_budget":   true,
	}
	if raw, ok := d.getKVSetting(ctx, "household_preferences"); ok && strings.TrimSpace(raw) != "" {
		var stored map[string]any
		if json.Unmarshal([]byte(raw), &stored) == nil {
			for k, v := range stored {
				prefs[k] = v
			}
		}
	}
	return prefs
}

func (d *Domain) handleGetPreferences(w http.ResponseWriter, r *http.Request) {
	prefs := d.loadPreferences(r.Context())
	resp := map[string]any{"preferences": prefs}
	for k, v := range prefs {
		resp[k] = v
	}
	writeJSON(w, http.StatusOK, resp)
}

func (d *Domain) handleUpdatePreferences(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PrimaryCheckingAccountIDs []int64 `json:"primary_checking_account_ids"`
		DefaultTheme              *string `json:"default_theme"`
		AutoCreateMonthlyBudget   *bool   `json:"auto_create_monthly_budget"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON body.")
		return
	}

	ctx := r.Context()
	prefs := d.loadPreferences(ctx)
	if body.PrimaryCheckingAccountIDs != nil {
		prefs["primary_checking_account_ids"] = body.PrimaryCheckingAccountIDs
	}
	if body.DefaultTheme != nil {
		th := strings.TrimSpace(*body.DefaultTheme)
		if !validThemes[th] {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid theme: %q", th))
			return
		}
		prefs["default_theme"] = th
	}
	if body.AutoCreateMonthlyBudget != nil {
		prefs["auto_create_monthly_budget"] = *body.AutoCreateMonthlyBudget
	}

	raw, _ := json.Marshal(prefs)
	if err := d.setKVSetting(ctx, "household_preferences", string(raw), false, currentUserID(r)); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	resp := map[string]any{"preferences": prefs}
	for k, v := range prefs {
		resp[k] = v
	}
	writeJSON(w, http.StatusOK, resp)
}

func (d *Domain) handleGetAISettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	apiKey, model := d.resolveGeminiConfig(ctx)
	aiEnabled := ai.IsConfigured(apiKey)

	dbKey, hasDB := d.getKVSetting(ctx, "gemini_api_key")
	keySource := "none"
	if hasDB && strings.TrimSpace(dbKey) != "" {
		keySource = "database"
	} else if apiKey != "" {
		keySource = "env_or_file"
	} else if aiEnabled {
		keySource = "agy_bridge"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ai_enabled":        aiEnabled,
		"gemini_configured": aiEnabled,
		"key_source":        keySource,
		"gemini_model":      model,
		"default_model":     defaultGeminiModel,
		"available_models":  availableGeminiModels,
	})
}

func (d *Domain) handleUpdateAISettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GeminiAPIKey *string `json:"gemini_api_key"`
		GeminiModel  *string `json:"gemini_model"`
		Clear        bool    `json:"clear"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON body.")
		return
	}

	ctx := r.Context()
	uid := currentUserID(r)
	if body.Clear {
		if err := d.deleteKVSetting(ctx, "gemini_api_key"); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else if body.GeminiAPIKey != nil && strings.TrimSpace(*body.GeminiAPIKey) != "" {
		if err := d.setKVSetting(ctx, "gemini_api_key", strings.TrimSpace(*body.GeminiAPIKey), true, uid); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	modelUpdated := false
	if body.GeminiModel != nil && strings.TrimSpace(*body.GeminiModel) != "" {
		cleanModel := truncateStr(strings.TrimSpace(*body.GeminiModel), 80)
		if err := d.setKVSetting(ctx, "gemini_model", cleanModel, false, uid); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		modelUpdated = true
	}

	d.recordAudit(ctx, "settings.ai.updated", uid, map[string]any{
		"cleared":       body.Clear,
		"model_updated": modelUpdated,
	})

	apiKey, model := d.resolveGeminiConfig(ctx)
	aiEnabled := ai.IsConfigured(apiKey)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"ai_enabled":        aiEnabled,
		"gemini_configured": aiEnabled,
		"gemini_model":      model,
		"default_model":     defaultGeminiModel,
		"available_models":  availableGeminiModels,
	})
}

func (d *Domain) handleTriggerBudgetReview(w http.ResponseWriter, r *http.Request) {
	monthStart := parseMonthStart(r.URL.Query().Get("month"))
	insight, err := d.runMonthlyBudgetReview(r.Context(), monthStart)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"month":   monthStart.Format("2006-01"),
		"insight": insight,
	})
}

func parseGmailSlot(r *http.Request) (int, error) {
	v, err := pathInt64(r, "slot")
	if err != nil || (v != 1 && v != 2) {
		return 0, errors.New("Gmail account slot must be 1 or 2.")
	}
	return int(v), nil
}

func prepareGmailSecret(authMode, rawSecret string) string {
	clean := strings.TrimSpace(rawSecret)
	if authMode == "gmail_oauth" && clean != "" && !strings.HasPrefix(clean, "{") {
		b, _ := json.Marshal(map[string]string{"refresh_token": clean})
		return string(b)
	}
	return clean
}

func (d *Domain) handleGetGmailSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	slots, err := queryRowsMaps(ctx, d.db, `
		SELECT id, account_slot, email_address, display_label, auth_mode,
		       (credentials_encrypted <> '') AS has_credentials,
		       gmail_label, search_query, is_enabled, last_synced_at, last_error,
		       created_at, updated_at
		FROM ops.gmail_connections
		ORDER BY account_slot ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	recentMsgs, err := queryRowsMaps(ctx, d.db, `
		SELECT m.id, m.connection_id, c.account_slot, c.email_address,
		       m.external_message_id, m.subject, m.sender, m.received_at,
		       m.intake_document_id, m.status, m.created_at
		FROM ops.gmail_ingested_messages m
		JOIN ops.gmail_connections c ON c.id = m.connection_id
		ORDER BY m.created_at DESC, m.id DESC
		LIMIT 20
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"slots": slots, "recent_messages": recentMsgs})
}

func (d *Domain) handleUpsertGmailSlot(w http.ResponseWriter, r *http.Request) {
	slot, err := parseGmailSlot(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		EmailAddress string  `json:"email_address"`
		DisplayLabel string  `json:"display_label"`
		AuthMode     string  `json:"auth_mode"`
		Secret       *string `json:"secret"`
		GmailLabel   string  `json:"gmail_label"`
		SearchQuery  string  `json:"search_query"`
		IsEnabled    *bool   `json:"is_enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON body.")
		return
	}

	emailAddr := strings.TrimSpace(body.EmailAddress)
	if len(emailAddr) < 3 || len(emailAddr) > 254 {
		writeErr(w, http.StatusBadRequest, "email_address must be between 3 and 254 characters.")
		return
	}
	authMode := firstNonEmpty(strings.TrimSpace(body.AuthMode), "imap_app_password")
	if authMode != "imap_app_password" && authMode != "gmail_oauth" {
		writeErr(w, http.StatusBadRequest, "auth_mode must be 'imap_app_password' or 'gmail_oauth'.")
		return
	}
	gmailLabel := firstNonEmpty(strings.TrimSpace(body.GmailLabel), "Budget")
	isEnabled := true
	if body.IsEnabled != nil {
		isEnabled = *body.IsEnabled
	}

	ctx := r.Context()
	existing, _ := queryRowMap(ctx, d.db, `SELECT id, credentials_encrypted FROM ops.gmail_connections WHERE account_slot = $1`, slot)

	var credEnc string
	if body.Secret != nil && strings.TrimSpace(*body.Secret) != "" {
		normalized := prepareGmailSecret(authMode, *body.Secret)
		enc, encErr := EncryptSecret(normalized, d.secretKey)
		if encErr != nil {
			writeErr(w, http.StatusInternalServerError, encErr.Error())
			return
		}
		credEnc = enc
	} else if existing != nil {
		credEnc = toString(existing["credentials_encrypted"])
	} else {
		writeErr(w, http.StatusBadRequest, "A credential secret (App Password or OAuth refresh token) is required when creating a Gmail slot.")
		return
	}

	saved, err := queryRowMap(ctx, d.db, `
		INSERT INTO ops.gmail_connections (
			account_slot, email_address, display_label, auth_mode,
			credentials_encrypted, gmail_label, search_query, is_enabled, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
		ON CONFLICT (account_slot) DO UPDATE SET
			email_address = EXCLUDED.email_address,
			display_label = EXCLUDED.display_label,
			auth_mode = EXCLUDED.auth_mode,
			credentials_encrypted = EXCLUDED.credentials_encrypted,
			gmail_label = EXCLUDED.gmail_label,
			search_query = EXCLUDED.search_query,
			is_enabled = EXCLUDED.is_enabled,
			last_error = '',
			updated_at = NOW()
		RETURNING id, account_slot, email_address, display_label, auth_mode,
		          (credentials_encrypted <> '') AS has_credentials,
		          gmail_label, search_query, is_enabled, last_synced_at, last_error,
		          created_at, updated_at
	`, slot, emailAddr, truncateStr(strings.TrimSpace(body.DisplayLabel), 120), authMode, credEnc,
		truncateStr(gmailLabel, 120), truncateStr(strings.TrimSpace(body.SearchQuery), 300), isEnabled)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	d.recordAudit(ctx, "settings.gmail.updated", currentUserID(r), map[string]any{"slot": slot, "auth_mode": authMode})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "slot": saved})
}

func (d *Domain) handleDeleteGmailSlot(w http.ResponseWriter, r *http.Request) {
	slot, err := parseGmailSlot(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	var deletedID int64
	if err := d.db.QueryRow(ctx, `DELETE FROM ops.gmail_connections WHERE account_slot = $1 RETURNING id`, slot).Scan(&deletedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Sprintf("Gmail slot %d is not configured.", slot))
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	d.recordAudit(ctx, "settings.gmail.deleted", currentUserID(r), map[string]any{"slot": slot})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "slot": slot})
}

func (d *Domain) handleTestGmailSlot(w http.ResponseWriter, r *http.Request) {
	slot, err := parseGmailSlot(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		EmailAddress *string `json:"email_address"`
		AuthMode     *string `json:"auth_mode"`
		Secret       *string `json:"secret"`
		GmailLabel   *string `json:"gmail_label"`
	}
	_ = decodeJSON(r, &body)

	ctx := r.Context()
	existing, _ := queryRowMap(ctx, d.db, `SELECT * FROM ops.gmail_connections WHERE account_slot = $1`, slot)

	emailAddr := ""
	if body.EmailAddress != nil && strings.TrimSpace(*body.EmailAddress) != "" {
		emailAddr = strings.TrimSpace(*body.EmailAddress)
	} else if existing != nil {
		emailAddr = strings.TrimSpace(toString(existing["email_address"]))
	}

	authMode := "imap_app_password"
	if body.AuthMode != nil && strings.TrimSpace(*body.AuthMode) != "" {
		authMode = strings.TrimSpace(*body.AuthMode)
	} else if existing != nil && strings.TrimSpace(toString(existing["auth_mode"])) != "" {
		authMode = strings.TrimSpace(toString(existing["auth_mode"]))
	}

	gmailLabel := "Budget"
	if body.GmailLabel != nil && strings.TrimSpace(*body.GmailLabel) != "" {
		gmailLabel = strings.TrimSpace(*body.GmailLabel)
	} else if existing != nil && strings.TrimSpace(toString(existing["gmail_label"])) != "" {
		gmailLabel = strings.TrimSpace(toString(existing["gmail_label"]))
	}

	var secretVal string
	if body.Secret != nil && strings.TrimSpace(*body.Secret) != "" {
		secretVal = prepareGmailSecret(authMode, *body.Secret)
	} else if existing != nil && strings.TrimSpace(toString(existing["credentials_encrypted"])) != "" {
		secretVal = DecryptSecret(toString(existing["credentials_encrypted"]), d.secretKey, true)
	} else {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("Gmail slot %d is not configured and no secret provided.", slot))
		return
	}

	res := d.testGmailConnection(ctx, emailAddr, authMode, secretVal, gmailLabel)
	writeJSON(w, http.StatusOK, res)
}

func (d *Domain) handleSyncGmailNow(w http.ResponseWriter, r *http.Request) {
	var slotPtr *int
	if raw := strings.TrimSpace(r.URL.Query().Get("slot")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || (v != 1 && v != 2) {
			writeErr(w, http.StatusBadRequest, "Gmail account slot must be 1 or 2.")
			return
		}
		slotPtr = &v
	}

	summary, err := d.syncGmailConnections(r.Context(), slotPtr)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if ids, ok := summary["created_document_ids"].([]int64); ok {
		for _, id := range ids {
			d.spawnIntakeProcessing(id)
		}
	}
	writeJSON(w, http.StatusOK, summary)
}

func resolveUploadMime(contentType, filename string) string {
	raw := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if raw == "image/jpg" {
		return "image/jpeg"
	}
	if strings.HasPrefix(raw, "image/") || raw == "application/pdf" || strings.HasPrefix(raw, "text/") {
		return raw
	}
	lowFn := strings.ToLower(filename)
	for ext, inferred := range extToUploadMime {
		if strings.HasSuffix(lowFn, ext) {
			return inferred
		}
	}
	return ""
}

func (d *Domain) handleUploadIntakeDocument(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(maxIntakeUploadBytes + (2 << 20)); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid multipart form upload.")
		return
	}

	cleanHint := strings.ToLower(strings.TrimSpace(r.FormValue("hint_type")))
	if cleanHint == "" {
		cleanHint = "auto"
	}
	if !validHintTypes[cleanHint] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid hint_type: %q", cleanHint))
		return
	}

	cleanSource := strings.ToLower(strings.TrimSpace(r.FormValue("source")))
	if cleanSource == "" {
		cleanSource = "upload"
	}
	if !validSources[cleanSource] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid source: %q", cleanSource))
		return
	}
	userInstructions := truncateStr(strings.TrimSpace(r.FormValue("user_instructions")), 2000)

	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Missing uploaded file.")
		return
	}
	defer func() { _ = file.Close() }()

	rawBytes, err := io.ReadAll(io.LimitReader(file, maxIntakeUploadBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Failed to read uploaded file.")
		return
	}
	if len(rawBytes) == 0 {
		writeErr(w, http.StatusBadRequest, "Uploaded file is empty.")
		return
	}
	if len(rawBytes) > maxIntakeUploadBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "File too large (maximum 15 MB).")
		return
	}

	filename := truncateStr(firstNonEmpty(strings.TrimSpace(header.Filename), "upload"), 200)
	mimeType := resolveUploadMime(header.Header.Get("Content-Type"), filename)
	if mimeType == "" {
		mimeType = resolveUploadMime(http.DetectContentType(rawBytes), filename)
	}
	if mimeType == "" {
		writeErr(w, http.StatusBadRequest, "Unsupported file type. Upload an image (JPG/PNG/WebP/HEIC), PDF, or text file.")
		return
	}

	b64Payload := base64.StdEncoding.EncodeToString(rawBytes)
	rawText := ""
	if strings.HasPrefix(mimeType, "text/") {
		rawText = truncateStr(string(rawBytes), 35000)
	}

	doc, err := queryRowMap(r.Context(), d.db, `
		INSERT INTO ops.intake_documents (
			source, hint_type, detected_type, filename, mime_type,
			file_bytes_b64, raw_text, user_instructions, status
		)
		VALUES ($1, $2, 'pending', $3, $4, $5, $6, $7, 'queued')
		RETURNING `+intakeListCols,
		cleanSource, cleanHint, filename, mimeType, b64Payload, rawText, userInstructions)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	docID := toInt64(doc["id"])
	d.spawnIntakeProcessing(docID)

	resp := make(map[string]any, len(doc)+1)
	for k, v := range doc {
		resp[k] = v
	}
	resp["document"] = doc
	writeJSON(w, http.StatusAccepted, resp)
}

func (d *Domain) handleListIntakeDocuments(w http.ResponseWriter, r *http.Request) {
	rows, err := queryRowsMaps(r.Context(), d.db, `
		SELECT `+intakeListCols+`
		FROM ops.intake_documents
		ORDER BY created_at DESC, id DESC
		LIMIT 50
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": rows, "documents": rows})
}

func (d *Domain) handleGetIntakeDocument(w http.ResponseWriter, r *http.Request) {
	docID, err := pathInt64(r, "doc_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid document id.")
		return
	}
	doc, err := queryRowMap(r.Context(), d.db, `SELECT `+intakeListCols+` FROM ops.intake_documents WHERE id = $1`, docID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Intake document not found.")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp := make(map[string]any, len(doc)+1)
	for k, v := range doc {
		resp[k] = v
	}
	resp["document"] = doc
	writeJSON(w, http.StatusOK, resp)
}

func (d *Domain) handleConfirmIntakeDocument(w http.ResponseWriter, r *http.Request) {
	docID, err := pathInt64(r, "doc_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid document id.")
		return
	}
	var body struct {
		Overrides map[string]any `json:"overrides"`
	}
	_ = decodeJSON(r, &body)

	res, err := d.applyIntakeDocument(r.Context(), docID, body.Overrides)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			status = http.StatusNotFound
		}
		writeErr(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (d *Domain) handleReprocessIntakeDocument(w http.ResponseWriter, r *http.Request) {
	docID, err := pathInt64(r, "doc_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid document id.")
		return
	}
	var body struct {
		UserInstructions *string `json:"user_instructions"`
		HintType         *string `json:"hint_type"`
	}
	_ = decodeJSON(r, &body)

	ctx := r.Context()
	existing, err := queryRowMap(ctx, d.db, `SELECT id, hint_type, user_instructions FROM ops.intake_documents WHERE id = $1`, docID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Intake document not found.")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	updatedHint := toString(existing["hint_type"])
	if body.HintType != nil {
		ch := strings.ToLower(strings.TrimSpace(*body.HintType))
		if !validHintTypes[ch] {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid hint_type: %q", *body.HintType))
			return
		}
		updatedHint = ch
	}
	updatedInstr := toString(existing["user_instructions"])
	if body.UserInstructions != nil {
		updatedInstr = truncateStr(strings.TrimSpace(*body.UserInstructions), 2000)
	}

	doc, err := queryRowMap(ctx, d.db, `
		UPDATE ops.intake_documents
		SET hint_type = $1,
			user_instructions = $2,
			detected_type = 'pending',
			status = 'queued',
			error_message = '',
			updated_at = NOW()
		WHERE id = $3
		RETURNING `+intakeListCols, updatedHint, updatedInstr, docID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	d.spawnIntakeProcessing(docID)

	resp := make(map[string]any, len(doc)+1)
	for k, v := range doc {
		resp[k] = v
	}
	resp["document"] = doc
	writeJSON(w, http.StatusAccepted, resp)
}

func (d *Domain) handleDeleteIntakeDocument(w http.ResponseWriter, r *http.Request) {
	docID, err := pathInt64(r, "doc_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid document id.")
		return
	}
	var deletedID int64
	if err := d.db.QueryRow(r.Context(), `DELETE FROM ops.intake_documents WHERE id = $1 RETURNING id`, docID).Scan(&deletedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Intake document not found.")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": docID})
}

// ============================================================================
// Small Package-Local Utility Helpers
// ============================================================================

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func nonEmptySlice(vals ...string) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

func truncateStr(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

func dateOnlyUTC(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func absDays(a, b time.Time) int {
	diff := dateOnlyUTC(a).Sub(dateOnlyUTC(b))
	if diff < 0 {
		diff = -diff
	}
	return int(math.Round(diff.Hours() / 24.0))
}

func parseOptionalFloatPtr(v any) *float64 {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
		return nil
	}
	f := round2(toFloat(v))
	return &f
}

func parseOptionalDateAny(v any) *time.Time {
	if v == nil {
		return nil
	}
	if t, ok := v.(time.Time); ok {
		d := dateOnlyUTC(t)
		return &d
	}
	s := strings.TrimSpace(toString(v))
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return &t
		}
	}
	return nil
}
