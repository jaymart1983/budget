package domain

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---------------------------------------------------------------------------
// Unified AI /import Hub: Multi-File Parser (Images, PDF, CSV, OFX/QFX,
// DOCX, XLSX/XLS, TXT) + Interactive AI Chat + Cross-Section Apply Engine
// ---------------------------------------------------------------------------

const maxUnifiedImportBytes = 25 * 1024 * 1024

// ImportFileSummary describes a parsed uploaded file in an import session.
type ImportFileSummary struct {
	Filename   string `json:"filename"`
	MimeType   string `json:"mime_type"`
	Extension  string `json:"extension"`
	SizeBytes  int64  `json:"size_bytes"`
	ParseMode  string `json:"parse_mode"` // "multimodal" | "csv" | "ofx" | "docx" | "xlsx" | "text"
	Preview    string `json:"preview"`
	RowCount   int    `json:"row_count,omitempty"`
}

// ImportProposedChange is a structured, reviewable, editable mutation proposed by AI.
type ImportProposedChange struct {
	ID            string         `json:"id"`
	Selected      bool           `json:"selected"`
	TargetSection string         `json:"target_section"` // "ledger" | "accounts" | "income_taxes" | "debts_assets" | "retirement" | "budget"
	Action        string         `json:"action"`         // "create_transaction" | "update_account_balance" | "create_account" | "create_budget_item" | "upsert_income" | "update_debt"
	Title         string         `json:"title"`
	Description   string         `json:"description"`
	Amount        float64        `json:"amount"`
	Date          string         `json:"date,omitempty"`
	AccountName   string         `json:"account_name,omitempty"`
	CategoryName  string         `json:"category_name,omitempty"`
	Fields        map[string]any `json:"fields,omitempty"`
}

// ImportChatMessage represents a turn in the interactive AI chat thread.
type ImportChatMessage struct {
	Role      string `json:"role"` // "user" | "assistant"
	Content   string `json:"content"`
	Timestamp string `json:"timestamp"`
}

// registerImportHubRoutes mounts Unified AI /import endpoints.
func (d *Domain) registerImportHubRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/import/sessions", d.authWrap(d.handleListImportSessions))
	mux.Handle("GET /api/import/sessions/{session_id}", d.authWrap(d.handleGetImportSession))
	mux.Handle("DELETE /api/import/sessions/{session_id}", d.authWrap(d.handleDeleteImportSession))
	mux.Handle("POST /api/import/analyze", d.authWrap(d.handleImportAnalyze))
	mux.Handle("POST /api/import/sessions/{session_id}/chat", d.authWrap(d.handleImportSessionChat))
	mux.Handle("POST /api/import/sessions/{session_id}/apply", d.authWrap(d.handleImportSessionApply))
}

// ---------------------------------------------------------------------------
// Pure-Go Multi-Format Extractors (DOCX, XLSX, OFX/QFX, CSV, TXT)
// ---------------------------------------------------------------------------

// ExtractDOCXText extracts paragraphs and table text from a .docx zip archive in pure Go.
func ExtractDOCXText(raw []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", fmt.Errorf("invalid docx archive: %w", err)
	}
	var docFile *zip.File
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			docFile = f
			break
		}
	}
	if docFile == nil {
		return "", errors.New("docx missing word/document.xml")
	}
	rc, err := docFile.Open()
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()

	dec := xml.NewDecoder(rc)
	var out strings.Builder
	var para strings.Builder
	for {
		tok, tErr := dec.Token()
		if tErr == io.EOF {
			break
		}
		if tErr != nil {
			return out.String(), tErr
		}
		switch el := tok.(type) {
		case xml.StartElement:
			if el.Name.Local == "tab" {
				para.WriteString("\t")
			} else if el.Name.Local == "br" {
				para.WriteString("\n")
			}
		case xml.CharData:
			para.Write(el)
		case xml.EndElement:
			if el.Name.Local == "tc" {
				para.WriteString(" | ")
			} else if el.Name.Local == "p" || el.Name.Local == "tr" {
				line := strings.TrimSpace(para.String())
				if line != "" {
					out.WriteString(line)
					out.WriteString("\n")
				}
				para.Reset()
			}
		}
	}
	if tail := strings.TrimSpace(para.String()); tail != "" {
		out.WriteString(tail)
		out.WriteString("\n")
	}
	return strings.TrimSpace(out.String()), nil
}

// ExtractXLSXText extracts shared strings and worksheet cells from an .xlsx archive in pure Go.
func ExtractXLSXText(raw []byte) (string, int, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", 0, fmt.Errorf("invalid xlsx archive: %w", err)
	}

	sharedStrings := make([]string, 0)
	sheetFiles := make([]*zip.File, 0)
	for _, f := range zr.File {
		switch {
		case f.Name == "xl/sharedStrings.xml":
			if rc, oErr := f.Open(); oErr == nil {
				dec := xml.NewDecoder(rc)
				var inSI bool
				var cur strings.Builder
				for {
					tok, tErr := dec.Token()
					if tErr != nil {
						break
					}
					switch el := tok.(type) {
					case xml.StartElement:
						if el.Name.Local == "si" {
							inSI = true
							cur.Reset()
						}
					case xml.CharData:
						if inSI {
							cur.Write(el)
						}
					case xml.EndElement:
						if el.Name.Local == "si" {
							sharedStrings = append(sharedStrings, cur.String())
							inSI = false
						}
					}
				}
				_ = rc.Close()
			}
		case strings.HasPrefix(f.Name, "xl/worksheets/sheet") && strings.HasSuffix(f.Name, ".xml"):
			sheetFiles = append(sheetFiles, f)
		}
	}
	if len(sheetFiles) == 0 {
		return "", 0, errors.New("xlsx contains no worksheets")
	}

	var out strings.Builder
	totalRows := 0
	for sIdx, sf := range sheetFiles {
		rc, oErr := sf.Open()
		if oErr != nil {
			continue
		}
		if len(sheetFiles) > 1 {
			fmt.Fprintf(&out, "--- Sheet %d (%s) ---\n", sIdx+1, filepath.Base(sf.Name))
		}
		dec := xml.NewDecoder(rc)
		var rowCells []string
		var cellType string
		var cellVal strings.Builder
		var inV, inT bool
		for {
			tok, tErr := dec.Token()
			if tErr != nil {
				break
			}
			switch el := tok.(type) {
			case xml.StartElement:
				switch el.Name.Local {
				case "row":
					rowCells = rowCells[:0]
				case "c":
					cellType = ""
					cellVal.Reset()
					for _, attr := range el.Attr {
						if attr.Name.Local == "t" {
							cellType = attr.Value
						}
					}
				case "v":
					inV = true
				case "t":
					inT = true
				}
			case xml.CharData:
				if inV || inT {
					cellVal.Write(el)
				}
			case xml.EndElement:
				switch el.Name.Local {
				case "v":
					inV = false
				case "t":
					inT = false
				case "c":
					v := strings.TrimSpace(cellVal.String())
					if cellType == "s" {
						if idx, pErr := strconv.Atoi(v); pErr == nil && idx >= 0 && idx < len(sharedStrings) {
							v = sharedStrings[idx]
						}
					}
					rowCells = append(rowCells, v)
				case "row":
					nonEmpty := false
					for _, c := range rowCells {
						if strings.TrimSpace(c) != "" {
							nonEmpty = true
							break
						}
					}
					if nonEmpty {
						out.WriteString(strings.Join(rowCells, " | "))
						out.WriteString("\n")
						totalRows++
					}
				}
			}
		}
		_ = rc.Close()
		if totalRows >= 250 {
			break
		}
	}
	return strings.TrimSpace(out.String()), totalRows, nil
}

var (
	reOFXStmtTrn  = regexp.MustCompile(`(?is)<STMTTRN>(.*?)</STMTTRN>`)
	reOFXTagField = func(tag string) *regexp.Regexp {
		return regexp.MustCompile(`(?is)<` + tag + `>([^<\r\n]+)`)
	}
)

// ParseOFXTransactions extracts transactions from OFX/QFX SGML or XML payloads.
func ParseOFXTransactions(raw []byte) []ImportProposedChange {
	body := string(raw)
	blocks := reOFXStmtTrn.FindAllStringSubmatch(body, 200)
	reDate := reOFXTagField("DTPOSTED")
	reAmt := reOFXTagField("TRNAMT")
	reName := reOFXTagField("NAME")
	reMemo := reOFXTagField("MEMO")

	out := make([]ImportProposedChange, 0, len(blocks))
	for i, blk := range blocks {
		chunk := blk[1]
		dateStr := ""
		if m := reDate.FindStringSubmatch(chunk); len(m) > 1 {
			d := strings.TrimSpace(m[1])
			if len(d) >= 8 {
				dateStr = fmt.Sprintf("%s-%s-%s", d[0:4], d[4:6], d[6:8])
			}
		}
		amt := 0.0
		if m := reAmt.FindStringSubmatch(chunk); len(m) > 1 {
			amt, _ = strconv.ParseFloat(strings.TrimSpace(m[1]), 64)
		}
		name := ""
		if m := reName.FindStringSubmatch(chunk); len(m) > 1 {
			name = strings.TrimSpace(m[1])
		}
		memo := ""
		if m := reMemo.FindStringSubmatch(chunk); len(m) > 1 {
			memo = strings.TrimSpace(m[1])
		}
		if name == "" {
			name = memo
		}
		if name == "" {
			name = "OFX Transaction"
		}
		out = append(out, ImportProposedChange{
			ID:            fmt.Sprintf("ofx_%d", i+1),
			Selected:      true,
			TargetSection: "ledger",
			Action:        "create_transaction",
			Title:         name,
			Description:   memo,
			Amount:        round2(amt),
			Date:          dateStr,
		})
	}
	return out
}

// ParseCSVTransactions parses standard bank/card CSV exports into proposed ledger changes.
func ParseCSVTransactions(raw []byte) ([]ImportProposedChange, string) {
	r := csv.NewReader(bytes.NewReader(raw))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil || len(rows) < 2 {
		return nil, strings.TrimSpace(string(raw))
	}

	header := rows[0]
	dateCol, descCol, amtCol, debitCol, creditCol, catCol := -1, -1, -1, -1, -1, -1
	for idx, h := range header {
		low := strings.ToLower(strings.TrimSpace(h))
		switch {
		case dateCol == -1 && (strings.Contains(low, "date") || low == "posted"):
			dateCol = idx
		case descCol == -1 && (strings.Contains(low, "merchant") || strings.Contains(low, "desc") || strings.Contains(low, "payee") || low == "name"):
			descCol = idx
		case amtCol == -1 && (low == "amount" || strings.Contains(low, "amount")):
			amtCol = idx
		case debitCol == -1 && strings.Contains(low, "debit"):
			debitCol = idx
		case creditCol == -1 && strings.Contains(low, "credit"):
			creditCol = idx
		case catCol == -1 && strings.Contains(low, "category"):
			catCol = idx
		}
	}

	var preview strings.Builder
	maxPreview := len(rows)
	if maxPreview > 40 {
		maxPreview = 40
	}
	for i := 0; i < maxPreview; i++ {
		preview.WriteString(strings.Join(rows[i], " | "))
		preview.WriteString("\n")
	}

	if descCol == -1 || (amtCol == -1 && debitCol == -1 && creditCol == -1) {
		return nil, strings.TrimSpace(preview.String())
	}

	cleanNum := func(s string) (float64, bool) {
		c := strings.TrimSpace(s)
		if c == "" {
			return 0, false
		}
		neg := strings.HasPrefix(c, "(") && strings.HasSuffix(c, ")")
		c = strings.Trim(c, "()$ ")
		c = strings.ReplaceAll(c, ",", "")
		v, pErr := strconv.ParseFloat(c, 64)
		if pErr != nil {
			return 0, false
		}
		if neg {
			v = -math.Abs(v)
		}
		return round2(v), true
	}

	changes := make([]ImportProposedChange, 0, len(rows)-1)
	for i := 1; i < len(rows) && len(changes) < 150; i++ {
		row := rows[i]
		getCol := func(idx int) string {
			if idx >= 0 && idx < len(row) {
				return strings.TrimSpace(row[idx])
			}
			return ""
		}
		desc := getCol(descCol)
		if desc == "" {
			continue
		}
		var amt float64
		var okAmt bool
		if amtCol >= 0 {
			amt, okAmt = cleanNum(getCol(amtCol))
		}
		if !okAmt && debitCol >= 0 {
			if dVal, ok := cleanNum(getCol(debitCol)); ok && dVal != 0 {
				amt = -math.Abs(dVal)
				okAmt = true
			}
		}
		if !okAmt && creditCol >= 0 {
			if cVal, ok := cleanNum(getCol(creditCol)); ok && cVal != 0 {
				amt = math.Abs(cVal)
				okAmt = true
			}
		}
		if !okAmt {
			continue
		}
		rawDate := getCol(dateCol)
		isoDate := normalizeFlexibleDate(rawDate)
		changes = append(changes, ImportProposedChange{
			ID:            fmt.Sprintf("csv_%d", len(changes)+1),
			Selected:      true,
			TargetSection: "ledger",
			Action:        "create_transaction",
			Title:         desc,
			Description:   desc,
			Amount:        amt,
			Date:          isoDate,
			CategoryName:  getCol(catCol),
		})
	}
	return changes, strings.TrimSpace(preview.String())
}

func normalizeFlexibleDate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Now().UTC().Format("2006-01-02")
	}
	layouts := []string{"2006-01-02", "01/02/2006", "1/2/2006", "01/02/06", "1/2/06", "2006/01/02", "Jan 2, 2006"}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("2006-01-02")
		}
	}
	return time.Now().UTC().Format("2006-01-02")
}

// ClassifyImportHeuristically classifies documents deterministically when Gemini is unavailable.
func ClassifyImportHeuristically(files []ImportFileSummary, combinedText string, parsedTx []ImportProposedChange) (docClass, targetSection, summary string, changes []ImportProposedChange) {
	if len(parsedTx) > 0 {
		return "transactions_csv_ofx", "ledger",
			fmt.Sprintf("Parsed %d transaction(s) ready to review and import into your Ledger.", len(parsedTx)),
			parsedTx
	}
	low := strings.ToLower(combinedText)
	for _, f := range files {
		low += " " + strings.ToLower(f.Filename)
	}
	switch {
	case strings.Contains(low, "paystub") || strings.Contains(low, "earnings") || strings.Contains(low, "w-2") || strings.Contains(low, "gross pay"):
		return "paystub_tax", "income_taxes",
			"Classified as Paystub / Tax Form. Review or chat with AI to confirm gross/net pay and withholding details before applying to Income & Taxes.",
			[]ImportProposedChange{{
				ID: "chg_income_1", Selected: true, TargetSection: "income_taxes", Action: "upsert_income",
				Title: "Paystub Income Update", Description: "Confirm net per paycheck in chat before applying", Amount: 0,
			}}
	case strings.Contains(low, "mortgage") || strings.Contains(low, "loan") || strings.Contains(low, "escrow") || strings.Contains(low, "principal"):
		return "loan_mortgage", "debts_assets",
			"Classified as Loan / Mortgage Statement. Confirm principal balance, APR, and monthly payment in chat to update Assets & Debts.",
			[]ImportProposedChange{{
				ID: "chg_debt_1", Selected: true, TargetSection: "debts_assets", Action: "update_debt",
				Title: "Loan Balance Update", Description: "Confirm balance & APR in chat before applying", Amount: 0,
			}}
	case strings.Contains(low, "401k") || strings.Contains(low, "401(k)") || strings.Contains(low, "ira") || strings.Contains(low, "vanguard") || strings.Contains(low, "fidelity") || strings.Contains(low, "portfolio"):
		return "retirement_investment", "retirement",
			"Classified as 401(k) / Investment Statement. Review balance updates before applying to Retirement & Goals.",
			[]ImportProposedChange{{
				ID: "chg_ret_1", Selected: true, TargetSection: "retirement", Action: "update_account_balance",
				Title: "Retirement Balance Update", Description: "Confirm account & balance in chat before applying", Amount: 0,
			}}
	case strings.Contains(low, "budget") || strings.Contains(low, "monthly") && strings.Contains(low, "fixed"):
		return "budget_sheet", "budget",
			"Classified as Budget Sheet. Chat with AI to map rows into Fixed, Variable, or Annual budget items.",
			[]ImportProposedChange{}
	case strings.Contains(low, "statement") || strings.Contains(low, "checking") || strings.Contains(low, "credit card"):
		return "bank_statement", "accounts",
			"Classified as Bank / Credit Card Statement. Confirm account balance or transactions in chat before applying.",
			[]ImportProposedChange{}
	default:
		return "receipt", "ledger",
			"Document uploaded and parsed. Use the AI chat panel to clarify details or adjust any proposed changes before applying.",
			[]ImportProposedChange{}
	}
}

// ---------------------------------------------------------------------------
// HTTP Handlers: /api/import/*
// ---------------------------------------------------------------------------

func (d *Domain) handleListImportSessions(w http.ResponseWriter, r *http.Request) {
	rows, err := queryRowsMaps(r.Context(), d.db, `
		SELECT id, title, status, doc_class, target_section, files_json, summary,
		       proposed_changes_json, messages_json, applied_result_json, created_at, updated_at
		FROM fin.import_sessions
		ORDER BY updated_at DESC
		LIMIT 25
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": rows})
}

func (d *Domain) handleGetImportSession(w http.ResponseWriter, r *http.Request) {
	sid, err := pathInt64(r, "session_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid session_id")
		return
	}
	row, err := queryRowMap(r.Context(), d.db, `
		SELECT * FROM fin.import_sessions WHERE id = $1
	`, sid)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "import session not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": row})
}

func (d *Domain) handleDeleteImportSession(w http.ResponseWriter, r *http.Request) {
	sid, err := pathInt64(r, "session_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid session_id")
		return
	}
	_, err = d.db.Exec(r.Context(), `DELETE FROM fin.import_sessions WHERE id = $1`, sid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_id": sid})
}

func (d *Domain) handleImportAnalyze(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseMultipartForm(maxUnifiedImportBytes); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid multipart upload: "+err.Error())
		return
	}

	userNote := strings.TrimSpace(r.FormValue("prompt"))
	fileHeaders := r.MultipartForm.File["files"]
	if len(fileHeaders) == 0 {
		fileHeaders = r.MultipartForm.File["file"]
	}
	if len(fileHeaders) == 0 {
		writeErr(w, http.StatusBadRequest, "please upload at least one file")
		return
	}

	summaries := make([]ImportFileSummary, 0, len(fileHeaders))
	var combinedText strings.Builder
	var parsedTx []ImportProposedChange
	multimodalParts := make([]map[string]any, 0, len(fileHeaders)+1)

	for _, fh := range fileHeaders {
		f, err := fh.Open()
		if err != nil {
			continue
		}
		raw, rErr := io.ReadAll(io.LimitReader(f, maxUnifiedImportBytes))
		_ = f.Close()
		if rErr != nil || len(raw) == 0 {
			continue
		}

		ext := strings.ToLower(filepath.Ext(fh.Filename))
		mimeType := strings.TrimSpace(fh.Header.Get("Content-Type"))
		if mimeType == "" || mimeType == "application/octet-stream" {
			switch ext {
			case ".pdf":
				mimeType = "application/pdf"
			case ".png":
				mimeType = "image/png"
			case ".jpg", ".jpeg":
				mimeType = "image/jpeg"
			case ".webp":
				mimeType = "image/webp"
			case ".heic", ".heif":
				mimeType = "image/heic"
			case ".csv":
				mimeType = "text/csv"
			case ".txt":
				mimeType = "text/plain"
			default:
				mimeType = "application/octet-stream"
			}
		}

		fs := ImportFileSummary{
			Filename:  fh.Filename,
			MimeType:  mimeType,
			Extension: ext,
			SizeBytes: int64(len(raw)),
		}

		switch ext {
		case ".png", ".jpg", ".jpeg", ".webp", ".heic", ".heif", ".pdf":
			fs.ParseMode = "multimodal"
			fs.Preview = fmt.Sprintf("Sent directly to Gemini AI (%s, %d KB)", mimeType, max(1, len(raw)/1024))
			multimodalParts = append(multimodalParts, map[string]any{
				"inlineData": map[string]any{
					"mimeType": mimeType,
					"data":     base64.StdEncoding.EncodeToString(raw),
				},
			})
			fmt.Fprintf(&combinedText, "\n[Attached %s: %s (%d bytes)]\n", mimeType, fh.Filename, len(raw))

		case ".ofx", ".qfx":
			fs.ParseMode = "ofx"
			txs := ParseOFXTransactions(raw)
			parsedTx = append(parsedTx, txs...)
			fs.RowCount = len(txs)
			fs.Preview = fmt.Sprintf("Parsed %d OFX/QFX transactions", len(txs))
			fmt.Fprintf(&combinedText, "\n=== OFX File: %s (%d transactions) ===\n", fh.Filename, len(txs))
			for i, t := range txs {
				if i >= 40 {
					break
				}
				fmt.Fprintf(&combinedText, "%s | %s | %.2f\n", t.Date, t.Title, t.Amount)
			}

		case ".csv", ".tsv":
			fs.ParseMode = "csv"
			txs, prev := ParseCSVTransactions(raw)
			parsedTx = append(parsedTx, txs...)
			fs.RowCount = len(txs)
			fs.Preview = truncateStr(prev, 400)
			fmt.Fprintf(&combinedText, "\n=== CSV File: %s ===\n%s\n", fh.Filename, truncateStr(prev, 8000))

		case ".docx":
			fs.ParseMode = "docx"
			txt, dErr := ExtractDOCXText(raw)
			if dErr != nil {
				fs.Preview = "DOCX parse fallback: " + dErr.Error()
			} else {
				fs.Preview = truncateStr(txt, 400)
				fmt.Fprintf(&combinedText, "\n=== DOCX File: %s ===\n%s\n", fh.Filename, truncateStr(txt, 10000))
			}

		case ".xlsx":
			fs.ParseMode = "xlsx"
			txt, rows, xErr := ExtractXLSXText(raw)
			if xErr != nil {
				fs.Preview = "XLSX parse fallback: " + xErr.Error()
			} else {
				fs.RowCount = rows
				fs.Preview = truncateStr(txt, 400)
				fmt.Fprintf(&combinedText, "\n=== XLSX File: %s (%d rows) ===\n%s\n", fh.Filename, rows, truncateStr(txt, 10000))
			}

		default:
			fs.ParseMode = "text"
			txt := strings.TrimSpace(string(raw))
			fs.Preview = truncateStr(txt, 400)
			fmt.Fprintf(&combinedText, "\n=== File: %s ===\n%s\n", fh.Filename, truncateStr(txt, 8000))
		}
		summaries = append(summaries, fs)
	}

	// Gather live household accounts & categories for smart AI matching
	acctRows, _ := queryRowsMaps(ctx, d.db, `SELECT id, code, name, account_type, current_balance FROM fin.accounts WHERE is_active = TRUE ORDER BY name`)
	catRows, _ := queryRowsMaps(ctx, d.db, `SELECT id, name, group_name FROM fin.categories WHERE is_active = TRUE ORDER BY name`)

	var ctxMeta strings.Builder
	ctxMeta.WriteString("Active Accounts: ")
	for _, a := range acctRows {
		fmt.Fprintf(&ctxMeta, "%s (%s, bal $%.2f); ", toString(a["name"]), toString(a["account_type"]), toFloat(a["current_balance"]))
	}
	ctxMeta.WriteString("\nActive Categories: ")
	for _, c := range catRows {
		fmt.Fprintf(&ctxMeta, "%s; ", toString(c["name"]))
	}

	docClass, targetSection, summaryText, proposedChanges := ClassifyImportHeuristically(summaries, combinedText.String(), parsedTx)
	title := summaries[0].Filename
	if len(summaries) > 1 {
		title = fmt.Sprintf("%s (+%d more)", summaries[0].Filename, len(summaries)-1)
	}

	// Call Gemini AI when configured for intelligent classification & structured extraction
	if len(parsedTx) == 0 || userNote != "" {
		sysPrompt := `You are a meticulous household financial data import assistant.
Analyze the uploaded document(s) and return STRICT JSON matching:
{
  "title": "short descriptive title",
  "doc_class": "paystub_tax|bank_statement|loan_mortgage|retirement_investment|receipt|transactions_csv_ofx|budget_sheet|general",
  "target_section": "ledger|accounts|income_taxes|debts_assets|retirement|budget",
  "summary": "2-3 sentence friendly summary of what was found and any clarifying questions",
  "proposed_changes": [
    {
      "id": "chg_1",
      "selected": true,
      "target_section": "ledger|accounts|income_taxes|debts_assets|retirement|budget",
      "action": "create_transaction|update_account_balance|create_account|create_budget_item|upsert_income|update_debt",
      "title": "short item title",
      "description": "details",
      "amount": -42.50,
      "date": "YYYY-MM-DD",
      "account_name": "matching account name if known",
      "category_name": "matching category name if known",
      "fields": {}
    }
  ]
}
For expenses/outflows in ledger use negative amount; for income/deposits use positive amount. For account/debt balances and budget items use positive amount.`

		userPrompt := fmt.Sprintf("Context:\n%s\n\nUser note: %s\n\nExtracted Document Content:\n%s",
			ctxMeta.String(), userNote, truncateStr(combinedText.String(), 14000))
		parts := append(multimodalParts, map[string]any{"text": userPrompt})

		if parsed, _, _, _, gErr := d.callGeminiRaw(ctx, sysPrompt, parts, false, true, 60*time.Second); gErr == nil && parsed != nil {
			if t := strings.TrimSpace(toString(parsed["title"])); t != "" {
				title = t
			}
			if dc := strings.TrimSpace(toString(parsed["doc_class"])); dc != "" {
				docClass = dc
			}
			if ts := strings.TrimSpace(toString(parsed["target_section"])); ts != "" {
				targetSection = ts
			}
			if sm := strings.TrimSpace(toString(parsed["summary"])); sm != "" {
				summaryText = sm
			}
			if rawChanges, ok := parsed["proposed_changes"].([]any); ok && len(rawChanges) > 0 && len(parsedTx) == 0 {
				var aiChanges []ImportProposedChange
				if b, mErr := json.Marshal(rawChanges); mErr == nil {
					if json.Unmarshal(b, &aiChanges) == nil && len(aiChanges) > 0 {
						for i := range aiChanges {
							if aiChanges[i].ID == "" {
								aiChanges[i].ID = fmt.Sprintf("ai_%d", i+1)
							}
							if aiChanges[i].TargetSection == "" {
								aiChanges[i].TargetSection = targetSection
							}
						}
						proposedChanges = aiChanges
					}
				}
			}
		}
	}

	nowISO := time.Now().UTC().Format(time.RFC3339)
	messages := []ImportChatMessage{}
	if userNote != "" {
		messages = append(messages, ImportChatMessage{Role: "user", Content: userNote, Timestamp: nowISO})
	}
	messages = append(messages, ImportChatMessage{
		Role:      "assistant",
		Content:   summaryText,
		Timestamp: nowISO,
	})

	filesBytes, _ := json.Marshal(summaries)
	changesBytes, _ := json.Marshal(proposedChanges)
	msgBytes, _ := json.Marshal(messages)

	row, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.import_sessions (
			title, status, doc_class, target_section, files_json,
			extracted_text, summary, proposed_changes_json, messages_json
		)
		VALUES ($1, 'review', $2, $3, $4::jsonb, $5, $6, $7::jsonb, $8::jsonb)
		RETURNING *
	`, title, docClass, targetSection, string(filesBytes), truncateStr(combinedText.String(), 32000),
		summaryText, string(changesBytes), string(msgBytes))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{"session": row})
}

func (d *Domain) handleImportSessionChat(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sid, err := pathInt64(r, "session_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid session_id")
		return
	}

	var req struct {
		Message         string                 `json:"message"`
		ProposedChanges []ImportProposedChange `json:"proposed_changes"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Message) == "" {
		writeErr(w, http.StatusBadRequest, "message is required")
		return
	}

	session, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.import_sessions WHERE id = $1`, sid)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "import session not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var messages []ImportChatMessage
	if b, mErr := json.Marshal(session["messages_json"]); mErr == nil {
		_ = json.Unmarshal(b, &messages)
	}
	var currentChanges []ImportProposedChange
	if len(req.ProposedChanges) > 0 {
		currentChanges = req.ProposedChanges
	} else if b, mErr := json.Marshal(session["proposed_changes_json"]); mErr == nil {
		_ = json.Unmarshal(b, &currentChanges)
	}

	nowISO := time.Now().UTC().Format(time.RFC3339)
	userMsg := strings.TrimSpace(req.Message)
	messages = append(messages, ImportChatMessage{Role: "user", Content: userMsg, Timestamp: nowISO})

	replyText := "Got it — I've noted your instructions. You can edit any row directly in the Proposed Changes table or click Apply Selected Changes whenever you're ready."
	updatedChanges := currentChanges

	// Ask Gemini to respond conversationally AND return any refined proposed_changes
	changesJSON, _ := json.Marshal(currentChanges)
	histJSON, _ := json.Marshal(messages)
	sysPrompt := `You are an interactive financial import assistant helping a user review and refine proposed database updates from uploaded documents.
Return STRICT JSON:
{
  "reply": "concise helpful answer or confirmation of what you updated",
  "proposed_changes": [ ...updated full array of proposed changes matching the input schema... ]
}`
	userPrompt := fmt.Sprintf(
		"Document Class: %s | Target Section: %s\nExtracted Text:\n%s\n\nCurrent Proposed Changes:\n%s\n\nConversation:\n%s",
		toString(session["doc_class"]),
		toString(session["target_section"]),
		truncateStr(toString(session["extracted_text"]), 10000),
		string(changesJSON),
		string(histJSON),
	)

	chatCtx := withAIThreadID(ctx, fmt.Sprintf("import-session-%d", sid))
	if parsed, _, err := d.callGeminiJSON(chatCtx, sysPrompt, userPrompt, "", nil, false); err == nil && parsed != nil {
		if rep := strings.TrimSpace(toString(parsed["reply"])); rep != "" {
			replyText = rep
		}
		if rawChg, ok := parsed["proposed_changes"].([]any); ok {
			var next []ImportProposedChange
			if b, mErr := json.Marshal(rawChg); mErr == nil && json.Unmarshal(b, &next) == nil {
				updatedChanges = next
			}
		}
	}

	messages = append(messages, ImportChatMessage{
		Role:      "assistant",
		Content:   replyText,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})

	msgBytes, _ := json.Marshal(messages)
	chgBytes, _ := json.Marshal(updatedChanges)
	updated, err := queryRowMap(ctx, d.db, `
		UPDATE fin.import_sessions
		SET messages_json = $1::jsonb,
		    proposed_changes_json = $2::jsonb,
		    updated_at = NOW()
		WHERE id = $3
		RETURNING *
	`, string(msgBytes), string(chgBytes), sid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"reply":   replyText,
		"session": updated,
	})
}

func (d *Domain) handleImportSessionApply(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sid, err := pathInt64(r, "session_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid session_id")
		return
	}

	var req struct {
		Changes          []ImportProposedChange `json:"changes"`
		DefaultAccountID *int64                 `json:"default_account_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	session, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.import_sessions WHERE id = $1`, sid)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "import session not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	changes := req.Changes
	if len(changes) == 0 {
		if b, mErr := json.Marshal(session["proposed_changes_json"]); mErr == nil {
			_ = json.Unmarshal(b, &changes)
		}
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Preload accounts & categories for name resolution
	acctRows, _ := budgetQueryMaps(ctx, tx, `SELECT id, name, account_type FROM fin.accounts WHERE is_active = TRUE ORDER BY id ASC`)
	catRows, _ := budgetQueryMaps(ctx, tx, `SELECT id, name FROM fin.categories WHERE is_active = TRUE`)

	resolveAcctID := func(name string) int64 {
		low := strings.ToLower(strings.TrimSpace(name))
		if low != "" {
			for _, a := range acctRows {
				if strings.Contains(strings.ToLower(toString(a["name"])), low) {
					return toInt64(a["id"])
				}
			}
		}
		if req.DefaultAccountID != nil && *req.DefaultAccountID > 0 {
			return *req.DefaultAccountID
		}
		for _, a := range acctRows {
			if toString(a["account_type"]) == "checking" {
				return toInt64(a["id"])
			}
		}
		if len(acctRows) > 0 {
			return toInt64(acctRows[0]["id"])
		}
		return 0
	}

	resolveCatID := func(name string) any {
		low := strings.ToLower(strings.TrimSpace(name))
		if low == "" {
			return nil
		}
		for _, c := range catRows {
			if strings.ToLower(toString(c["name"])) == low || strings.Contains(strings.ToLower(toString(c["name"])), low) {
				return toInt64(c["id"])
			}
		}
		return nil
	}

	appliedCount := 0
	details := make([]string, 0)

	for _, chg := range changes {
		if !chg.Selected {
			continue
		}
		action := strings.ToLower(strings.TrimSpace(chg.Action))
		section := strings.ToLower(strings.TrimSpace(chg.TargetSection))

		switch {
		case action == "create_transaction" || section == "ledger":
			acctID := resolveAcctID(chg.AccountName)
			if acctID == 0 {
				continue
			}
			dt := normalizeFlexibleDate(chg.Date)
			merch := strings.TrimSpace(chg.Title)
			if merch == "" {
				merch = "Imported Transaction"
			}
			desc := strings.TrimSpace(chg.Description)
			if desc == "" {
				desc = merch
			}
			h := sha256.Sum256([]byte(fmt.Sprintf("imp|%d|%s|%s|%.2f|%s", acctID, dt, merch, chg.Amount, chg.ID)))
			extID := "imp_" + hex.EncodeToString(h[:10])
			catID := resolveCatID(chg.CategoryName)
			if _, iErr := tx.Exec(ctx, `
				INSERT INTO fin.transactions (
					account_id, external_id, posted_date, amount, merchant_name, description, category_id, source
				)
				VALUES ($1, $2, $3::date, $4, $5, $6, $7, 'import')
				ON CONFLICT (account_id, external_id) DO NOTHING
			`, acctID, extID, dt, round2(chg.Amount), merch, desc, catID); iErr == nil {
				appliedCount++
				details = append(details, fmt.Sprintf("Ledger: %s (%s)", merch, fmtFlowDollar(chg.Amount)))
			}

		case action == "update_account_balance" || action == "update_debt" || section == "accounts" || section == "debts_assets" || section == "retirement":
			acctID := resolveAcctID(chg.AccountName)
			if acctID == 0 {
				acctID = resolveAcctID(chg.Title)
			}
			if acctID > 0 {
				if _, uErr := tx.Exec(ctx, `
					UPDATE fin.accounts
					SET current_balance = $1, last_synced_at = NOW(), updated_at = NOW()
					WHERE id = $2
				`, round2(chg.Amount), acctID); uErr == nil {
					appliedCount++
					details = append(details, fmt.Sprintf("Account balance updated: %s → %s", chg.Title, fmtFlowDollar(chg.Amount)))
				}
			}

		case action == "create_budget_item" || section == "budget":
			name := strings.TrimSpace(chg.Title)
			if name == "" {
				continue
			}
			cadence := "monthly"
			if c := strings.TrimSpace(toString(chg.Fields["cadence"])); validCadences[c] {
				cadence = c
			}
			amtType := "fixed"
			itemKind := "bill"
			if strings.EqualFold(toString(chg.Fields["amount_type"]), "variable") {
				amtType = "variable"
				itemKind = "variable_bucket"
			}
			if cadence == "annual" || cadence == "semi_annual" || cadence == "quarterly" {
				itemKind = "sinking_fund"
			}
			var dueMonth any
			if dm := int(toInt64(chg.Fields["due_month"])); dm >= 1 && dm <= 12 {
				dueMonth = int16(dm)
			}
			acctID := resolveAcctID(chg.AccountName)
			var acctArg any
			if acctID > 0 {
				acctArg = acctID
			}
			if _, bErr := tx.Exec(ctx, `
				INSERT INTO fin.recurring_bills (
					name, cadence, item_kind, amount_type, expected_amount, due_month,
					account_id, funding_account_id, category_id, notes
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $7, $8, $9)
			`, name, cadence, itemKind, amtType, round2(math.Abs(chg.Amount)), dueMonth,
				acctArg, resolveCatID(chg.CategoryName), strings.TrimSpace(chg.Description)); bErr == nil {
				appliedCount++
				details = append(details, fmt.Sprintf("Budget item added: %s (%s)", name, fmtFlowDollar(math.Abs(chg.Amount))))
			}

		case action == "upsert_income" || section == "income_taxes":
			name := strings.TrimSpace(chg.Title)
			if name == "" {
				name = "Imported Paycheck"
			}
			if _, incErr := tx.Exec(ctx, `
				INSERT INTO fin.income_sources (earner_name, source_name, pay_cadence, gross_per_paycheck, net_per_paycheck, notes)
				VALUES ('Household', $1, 'semi_monthly', $2, $2, $3)
			`, name, round2(math.Abs(chg.Amount)), strings.TrimSpace(chg.Description)); incErr == nil {
				appliedCount++
				details = append(details, fmt.Sprintf("Income source added: %s (%s)", name, fmtFlowDollar(math.Abs(chg.Amount))))
			}
		}
	}

	resultBytes, _ := json.Marshal(map[string]any{
		"applied_count": appliedCount,
		"details":       details,
		"applied_at":    time.Now().UTC().Format(time.RFC3339),
	})
	chgBytes, _ := json.Marshal(changes)

	updatedSession, err := budgetQueryMap(ctx, tx, `
		UPDATE fin.import_sessions
		SET status = 'applied',
		    proposed_changes_json = $1::jsonb,
		    applied_result_json = $2::jsonb,
		    updated_at = NOW()
		WHERE id = $3
		RETURNING *
	`, string(chgBytes), string(resultBytes), sid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"applied_count": appliedCount,
		"details":       details,
		"session":       updatedSession,
	})
}
