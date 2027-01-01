package domain

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jaymart1983/homelab-ops/platform/pkg/ai"
)

// ---------------------------------------------------------------------------
// Full Multi-Year / Multi-State AI CPA Taxes Command Center (/taxes, 0028)
// Powered by platform/v0.14.0 pkg/ai (AI_PROVIDER=agy + Gemini fallback)
// ---------------------------------------------------------------------------

type TaxHomeCardMetric struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Tone  string `json:"tone,omitempty"` // "pos" | "neg" | "warn" | "sky" | "neutral"
}

type TaxHomeCard struct {
	ID        string              `json:"id"`
	Title     string              `json:"title"`
	Kind      string              `json:"kind"` // "refund_target" | "w4_advisor" | "readiness" | "opportunities" | "custom"
	Summary   string              `json:"summary"`
	Metrics   []TaxHomeCardMetric `json:"metrics,omitempty"`
	Items     []string            `json:"items,omitempty"`
	UpdatedAt string              `json:"updated_at,omitempty"`
}

type TaxFormLine struct {
	Line   string  `json:"line"`
	Label  string  `json:"label"`
	Amount float64 `json:"amount"`
	Source string  `json:"source"` // "estimated" | "verified"
	DocRef string  `json:"doc_ref,omitempty"`
	Notes  string  `json:"notes,omitempty"`
}

type TaxFormDTO struct {
	FormCode string        `json:"form_code"`
	Title    string        `json:"title"`
	Status   string        `json:"status"` // "estimated" | "verified"
	Lines    []TaxFormLine `json:"lines"`
}

type TaxLifeEvent struct {
	ID          string `json:"id"`
	Type        string `json:"type"` // "move" | "job_income" | "home" | "dependent" | "deduction" | "other"
	Title       string `json:"title"`
	Date        string `json:"date"`
	IsEstimated bool   `json:"is_estimated"`
	FromState   string `json:"from_state,omitempty"`
	ToState     string `json:"to_state,omitempty"`
	Notes       string `json:"notes,omitempty"`
}

type TaxYearStateDTO struct {
	ID               int64        `json:"id"`
	TaxYearID        int64        `json:"tax_year_id"`
	StateCode        string       `json:"state_code"`
	StateName        string       `json:"state_name"`
	ResidencyType    string       `json:"residency_type"` // "full_year" | "part_year" | "non_resident"
	StartDate        string       `json:"start_date,omitempty"`
	EndDate          string       `json:"end_date,omitempty"`
	IsEstimatedDates bool         `json:"is_estimated_dates"`
	TargetRefund     float64      `json:"target_refund"`
	Forms            []TaxFormDTO `json:"forms"`
	Verified         bool         `json:"verified"`
	SortOrder        int          `json:"sort_order"`
}

type TaxDocumentDTO struct {
	ID            int64          `json:"id"`
	TaxYearID     int64          `json:"tax_year_id"`
	DocType       string         `json:"doc_type"`
	Title         string         `json:"title"`
	IssuerName    string         `json:"issuer_name"`
	AccountID     *int64         `json:"account_id,omitempty"`
	Scope         string         `json:"scope"` // "federal" | "state" | "both"
	StateCode     string         `json:"state_code,omitempty"`
	Required      bool           `json:"required"`
	Status        string         `json:"status"` // "missing" | "uploaded" | "parsed" | "verified"
	FileName      string         `json:"file_name,omitempty"`
	MimeType      string         `json:"mime_type,omitempty"`
	ExtractedData map[string]any `json:"extracted_data,omitempty"`
	Notes         string         `json:"notes,omitempty"`
	UpdatedAt     string         `json:"updated_at,omitempty"`
}

type TaxYearSummary struct {
	ID                  int64                 `json:"id"`
	TaxYear             int                   `json:"tax_year"`
	Status              string                `json:"status"` // "planning" | "preparing" | "filed"
	FiledAt             string                `json:"filed_at,omitempty"`
	FilingStatus        string                `json:"filing_status"`
	DependentsCount     int                   `json:"dependents_count"`
	TargetFederalRefund float64               `json:"target_federal_refund"`
	TargetStateRefund   float64               `json:"target_state_refund"`
	NeverOwe            bool                  `json:"never_owe"`
	FederalVerified     bool                  `json:"federal_verified"`
	Verification        TaxVerificationStatus `json:"verification"`
}

type TaxVerificationStatus struct {
	FederalNeedsAttention bool            `json:"federal_needs_attention"`
	StateNeedsAttention   bool            `json:"state_needs_attention"`
	StatesNeedAttention   map[string]bool `json:"states_need_attention"`
	MissingRequiredCount  int             `json:"missing_required_count"`
	UnverifiedReqCount    int             `json:"unverified_required_count"`
	VerifiedRequiredCount int             `json:"verified_required_count"`
	TotalRequiredCount    int             `json:"total_required_count"`
	ReadinessPct          float64         `json:"readiness_pct"`
}

type TaxAccountSeed struct {
	ID              int64
	Name            string
	InstitutionName string
	AccountType     string
}

type TaxIncomeSeed struct {
	ID   int64
	Name string
}

type TaxCPAAction struct {
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

// TaxYearWorkspaceBundle holds the mutable in-memory representation of a tax year for pure Go CPA mutations.
type TaxYearWorkspaceBundle struct {
	TaxYear             int
	Status              string
	FilingStatus        string
	DependentsCount     int
	TargetFederalRefund float64
	TargetStateRefund   float64
	NeverOwe            bool
	AboutNarrative      string
	LifeEvents          []TaxLifeEvent
	HomeCards           []TaxHomeCard
	FederalForms        []TaxFormDTO
	FederalVerified     bool
	W4Recommendations   map[string]any
	States              []TaxYearStateDTO
	Documents           []TaxDocumentDTO
}

var validTaxDocTypes = map[string]bool{
	"w2": true, "1099_int": true, "1099_div": true, "1099_b": true, "1099_nec": true,
	"1098": true, "5498": true, "529": true, "childcare": true, "prior_return": true,
	"receipt": true, "other": true,
}

var validTaxFilingStatuses = map[string]bool{
	"mfj": true, "single": true, "mfs": true, "hoh": true,
}

// NormalizeTaxFilingStatus normalizes common filing status spellings & aliases
// ("MFJ", "married_filing_jointly", "Married Filing Jointly", "Head of Household", etc.)
// into one of the canonical DB values ("mfj", "single", "mfs", "hoh").
// When raw is empty or unrecognized, it falls back to fallback (or "mfj").
func NormalizeTaxFilingStatus(raw string, fallback string) string {
	clean := func(s string) string {
		s = strings.TrimSpace(s)
		s = strings.Trim(s, `"'`)
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.ReplaceAll(s, "-", "_")
		s = strings.Join(strings.Fields(s), "_")
		switch s {
		case "mfj", "married_filing_jointly", "married_jointly", "married_joint", "joint", "married":
			return "mfj"
		case "single", "s", "individual":
			return "single"
		case "mfs", "married_filing_separately", "married_separately", "married_separate", "separate":
			return "mfs"
		case "hoh", "head_of_household", "head_household":
			return "hoh"
		default:
			return ""
		}
	}
	if norm := clean(raw); norm != "" {
		return norm
	}
	if fb := clean(fallback); fb != "" {
		return fb
	}
	return "mfj"
}

var usStateNames = map[string]string{
	"AL": "Alabama", "AK": "Alaska", "AZ": "Arizona", "AR": "Arkansas", "CA": "California",
	"CO": "Colorado", "CT": "Connecticut", "DE": "Delaware", "DC": "District of Columbia", "FL": "Florida",
	"GA": "Georgia", "HI": "Hawaii", "ID": "Idaho", "IL": "Illinois", "IN": "Indiana",
	"IA": "Iowa", "KS": "Kansas", "KY": "Kentucky", "LA": "Louisiana", "ME": "Maine",
	"MD": "Maryland", "MA": "Massachusetts", "MI": "Michigan", "MN": "Minnesota", "MS": "Mississippi",
	"MO": "Missouri", "MT": "Montana", "NE": "Nebraska", "NV": "Nevada", "NH": "New Hampshire",
	"NJ": "New Jersey", "NM": "New Mexico", "NY": "New York", "NC": "North Carolina", "ND": "North Dakota",
	"OH": "Ohio", "OK": "Oklahoma", "OR": "Oregon", "PA": "Pennsylvania", "RI": "Rhode Island",
	"SC": "South Carolina", "SD": "South Dakota", "TN": "Tennessee", "TX": "Texas", "UT": "Utah",
	"VT": "Vermont", "VA": "Virginia", "WA": "Washington", "WV": "West Virginia", "WI": "Wisconsin",
	"WY": "Wyoming",
}

// ---------------------------------------------------------------------------
// Pure Go CPA Helpers (Unit-Tested)
// ---------------------------------------------------------------------------

// SelectDefaultTaxYear chooses the active unfiled filing year (e.g. 2026 while unfiled),
// automatically advancing to the next tax year (e.g. 2027) once the active filing year is marked filed.
func SelectDefaultTaxYear(years []TaxYearSummary, now time.Time) int {
	if len(years) == 0 {
		return now.Year()
	}
	// Active filing year: during Jan-Apr we are typically filing prior year (now.Year()-1) if unfiled,
	// otherwise current calendar year. If that year is already filed, advance to the earliest unfiled year >= it.
	unfiled := make([]int, 0, len(years))
	for _, y := range years {
		if strings.ToLower(strings.TrimSpace(y.Status)) != "filed" {
			unfiled = append(unfiled, y.TaxYear)
		}
	}
	if len(unfiled) == 0 {
		// All years filed -> return newest year
		best := years[0].TaxYear
		for _, y := range years {
			if y.TaxYear > best {
				best = y.TaxYear
			}
		}
		return best
	}
	sort.Ints(unfiled)
	// Earliest unfiled year is the current filing obligation (e.g., 2026 until filed, then automatically 2027!)
	return unfiled[0]
}

// ComputeTaxYearVerification computes the red/green verification highlights across Federal, State, and per-state tabs.
func ComputeTaxYearVerification(federalVerified bool, states []TaxYearStateDTO, docs []TaxDocumentDTO) TaxVerificationStatus {
	st := TaxVerificationStatus{
		StatesNeedAttention: make(map[string]bool, len(states)),
	}
	fedMissingOrUnverified := false
	stateMissingOrUnverified := false
	unverifiedByState := make(map[string]bool)

	for _, d := range docs {
		if !d.Required {
			continue
		}
		st.TotalRequiredCount++
		status := strings.ToLower(strings.TrimSpace(d.Status))
		if status == "verified" {
			st.VerifiedRequiredCount++
			continue
		}
		st.UnverifiedReqCount++
		if status == "missing" {
			st.MissingRequiredCount++
		}
		scope := strings.ToLower(strings.TrimSpace(d.Scope))
		if scope == "federal" || scope == "both" || scope == "" {
			fedMissingOrUnverified = true
		}
		if scope == "state" || scope == "both" || scope == "" {
			stateMissingOrUnverified = true
			if sc := strings.ToUpper(strings.TrimSpace(d.StateCode)); sc != "" {
				unverifiedByState[sc] = true
			} else {
				unverifiedByState["*"] = true
			}
		}
	}

	anyStateUnverified := false
	for _, s := range states {
		code := strings.ToUpper(strings.TrimSpace(s.StateCode))
		needs := !s.Verified || unverifiedByState[code] || unverifiedByState["*"]
		st.StatesNeedAttention[code] = needs
		if needs {
			anyStateUnverified = true
		}
	}

	st.FederalNeedsAttention = !federalVerified || fedMissingOrUnverified
	st.StateNeedsAttention = anyStateUnverified || (len(states) > 0 && stateMissingOrUnverified)
	if st.TotalRequiredCount > 0 {
		st.ReadinessPct = round2((float64(st.VerifiedRequiredCount) / float64(st.TotalRequiredCount)) * 100.0)
	} else if federalVerified && !anyStateUnverified {
		st.ReadinessPct = 100
	}
	return st
}

// GenerateRequiredTaxDocsFromAccounts builds deduplicated required tax checklist entries from household accounts & incomes.
func GenerateRequiredTaxDocsFromAccounts(accounts []TaxAccountSeed, incomes []TaxIncomeSeed, existing []TaxDocumentDTO) []TaxDocumentDTO {
	seenKey := make(map[string]bool, len(existing))
	for _, d := range existing {
		aid := int64(0)
		if d.AccountID != nil {
			aid = *d.AccountID
		}
		key := fmt.Sprintf("%s|%d|%s", strings.ToLower(d.DocType), aid, strings.ToLower(strings.TrimSpace(d.IssuerName)))
		seenKey[key] = true
	}

	out := make([]TaxDocumentDTO, 0)
	addIfNew := func(doc TaxDocumentDTO) {
		aid := int64(0)
		if doc.AccountID != nil {
			aid = *doc.AccountID
		}
		key := fmt.Sprintf("%s|%d|%s", strings.ToLower(doc.DocType), aid, strings.ToLower(strings.TrimSpace(doc.IssuerName)))
		if seenKey[key] {
			return
		}
		seenKey[key] = true
		out = append(out, doc)
	}

	for _, inc := range incomes {
		name := strings.TrimSpace(inc.Name)
		if name == "" {
			continue
		}
		addIfNew(TaxDocumentDTO{
			DocType:    "w2",
			Title:      fmt.Sprintf("Form W-2 — %s", name),
			IssuerName: name,
			Scope:      "both",
			Required:   true,
			Status:     "missing",
			Notes:      "Auto-detected from active household income source",
		})
	}

	for _, a := range accounts {
		issuer := strings.TrimSpace(a.InstitutionName)
		if issuer == "" || strings.EqualFold(issuer, "Manual") {
			issuer = strings.TrimSpace(a.Name)
		}
		aid := a.ID
		switch strings.ToLower(strings.TrimSpace(a.AccountType)) {
		case "savings":
			addIfNew(TaxDocumentDTO{
				DocType:    "1099_int",
				Title:      fmt.Sprintf("Form 1099-INT — %s", a.Name),
				IssuerName: issuer,
				AccountID:  &aid,
				Scope:      "both",
				Required:   true,
				Status:     "missing",
				Notes:      "Interest income statement for savings account",
			})
		case "investment":
			addIfNew(TaxDocumentDTO{
				DocType:    "1099_div",
				Title:      fmt.Sprintf("Form 1099-DIV — %s", a.Name),
				IssuerName: issuer,
				AccountID:  &aid,
				Scope:      "both",
				Required:   true,
				Status:     "missing",
				Notes:      "Dividends & distributions from taxable investment account",
			})
			addIfNew(TaxDocumentDTO{
				DocType:    "1099_b",
				Title:      fmt.Sprintf("Form 1099-B — %s", a.Name),
				IssuerName: issuer,
				AccountID:  &aid,
				Scope:      "both",
				Required:   true,
				Status:     "missing",
				Notes:      "Realized capital gains/losses from brokerage account",
			})
		case "retirement":
			addIfNew(TaxDocumentDTO{
				DocType:    "5498",
				Title:      fmt.Sprintf("Form 5498 — %s", a.Name),
				IssuerName: issuer,
				AccountID:  &aid,
				Scope:      "federal",
				Required:   true,
				Status:     "missing",
				Notes:      "IRA/HSA retirement contribution record",
			})
		case "mortgage":
			addIfNew(TaxDocumentDTO{
				DocType:    "1098",
				Title:      fmt.Sprintf("Form 1098 Mortgage Interest — %s", a.Name),
				IssuerName: issuer,
				AccountID:  &aid,
				Scope:      "both",
				Required:   true,
				Status:     "missing",
				Notes:      "Annual mortgage interest & property tax statement",
			})
		}
	}

	return out
}

// DefaultTaxHomeCards builds the initial AI-configurable card stack for a new tax year.
func DefaultTaxHomeCards(year int, targetFed, targetState float64) []TaxHomeCard {
	now := time.Now().UTC().Format(time.RFC3339)
	return []TaxHomeCard{
		{
			ID:      "refund_target",
			Title:   fmt.Sprintf("%d Refund vs. Target", year),
			Kind:    "refund_target",
			Summary: "Projected Federal and State refund compared against your Never-Owe withholding targets.",
			Metrics: []TaxHomeCardMetric{
				{Label: "Federal Target", Value: fmtFlowDollar(targetFed), Tone: "sky"},
				{Label: "State Target", Value: fmtFlowDollar(targetState), Tone: "sky"},
				{Label: "Never-Owe Guard", Value: "Active", Tone: "pos"},
			},
			UpdatedAt: now,
		},
		{
			ID:      "w4_advisor",
			Title:   "W-4 Withholding Advisor",
			Kind:    "w4_advisor",
			Summary: fmt.Sprintf("Calibrate paycheck withholding to stay near a %s Federal refund without owing in April.", fmtFlowDollar(targetFed)),
			Items: []string{
				"Ask the AI CPA on the right to calculate exact Line 4(c) extra withholding from your latest paystubs.",
				"Re-check withholding after any bonus, stock vest, or mid-year state move.",
			},
			UpdatedAt: now,
		},
		{
			ID:      "opportunities",
			Title:   "Tax Minimization Opportunities",
			Kind:    "opportunities",
			Summary: "Actionable levers analyzed across your household retirement, HSA, 529, and deduction profile.",
			Items: []string{
				"Maximize pre-tax 401(k) & HSA contributions to lower marginal federal and state brackets.",
				"Track deductible mortgage interest, property taxes, charitable gifts, and childcare credits.",
				"Upload W-2, 1099, and 1098 statements in Files to flip Estimated lines to Verified.",
			},
			UpdatedAt: now,
		},
	}
}

// DefaultFederalForms seeds standard Form 1040 + core Schedules with estimated baseline lines.
func DefaultFederalForms(year int) []TaxFormDTO {
	return []TaxFormDTO{
		{
			FormCode: "1040",
			Title:    fmt.Sprintf("Form 1040 — U.S. Individual Income Tax Return (%d)", year),
			Status:   "estimated",
			Lines: []TaxFormLine{
				{Line: "1a", Label: "Total wages, salaries, tips (Form W-2, Box 1)", Amount: 0, Source: "estimated"},
				{Line: "2b", Label: "Taxable interest (Schedule B / 1099-INT)", Amount: 0, Source: "estimated"},
				{Line: "3b", Label: "Ordinary dividends (Schedule B / 1099-DIV)", Amount: 0, Source: "estimated"},
				{Line: "7", Label: "Capital gain or loss (Schedule D / 1099-B)", Amount: 0, Source: "estimated"},
				{Line: "9", Label: "Total income", Amount: 0, Source: "estimated"},
				{Line: "11", Label: "Adjusted Gross Income (AGI)", Amount: 0, Source: "estimated"},
				{Line: "12", Label: "Standard or Itemized Deduction (Schedule A)", Amount: 30000, Source: "estimated"},
				{Line: "15", Label: "Taxable income", Amount: 0, Source: "estimated"},
				{Line: "16", Label: "Federal income tax", Amount: 0, Source: "estimated"},
				{Line: "19", Label: "Child tax credit / credit for other dependents (Schedule 8812)", Amount: 0, Source: "estimated"},
				{Line: "24", Label: "Total tax", Amount: 0, Source: "estimated"},
				{Line: "25a", Label: "Federal income tax withheld from Form(s) W-2", Amount: 0, Source: "estimated"},
				{Line: "34", Label: "Estimated Federal Refund (Overpaid)", Amount: 0, Source: "estimated"},
				{Line: "37", Label: "Amount You Owe", Amount: 0, Source: "estimated"},
			},
		},
		{
			FormCode: "Schedule A",
			Title:    "Schedule A — Itemized Deductions",
			Status:   "estimated",
			Lines: []TaxFormLine{
				{Line: "5e", Label: "State and local taxes (SALT cap)", Amount: 0, Source: "estimated"},
				{Line: "8a", Label: "Home mortgage interest (Form 1098)", Amount: 0, Source: "estimated"},
				{Line: "11", Label: "Gifts to charity by cash or check", Amount: 0, Source: "estimated"},
				{Line: "17", Label: "Total itemized deductions", Amount: 0, Source: "estimated"},
			},
		},
		{
			FormCode: "Schedule B",
			Title:    "Schedule B — Interest and Ordinary Dividends",
			Status:   "estimated",
			Lines: []TaxFormLine{
				{Line: "4", Label: "Total taxable interest (1099-INT)", Amount: 0, Source: "estimated"},
				{Line: "6", Label: "Total ordinary dividends (1099-DIV)", Amount: 0, Source: "estimated"},
			},
		},
		{
			FormCode: "Schedule 8889",
			Title:    "Form 8889 — Health Savings Accounts (HSAs)",
			Status:   "estimated",
			Lines: []TaxFormLine{
				{Line: "2", Label: "HSA contributions you made", Amount: 0, Source: "estimated"},
				{Line: "9", Label: "Employer HSA contributions (W-2 Box 12 Code W)", Amount: 0, Source: "estimated"},
				{Line: "13", Label: "HSA deduction", Amount: 0, Source: "estimated"},
			},
		},
	}
}

// DefaultStateForms returns an initial state return template.
func DefaultStateForms(year int, stateCode, stateName string) []TaxFormDTO {
	sc := strings.ToUpper(strings.TrimSpace(stateCode))
	sn := strings.TrimSpace(stateName)
	if sn == "" {
		sn = usStateNames[sc]
	}
	if sn == "" {
		sn = sc
	}
	return []TaxFormDTO{
		{
			FormCode: fmt.Sprintf("%s-Return", sc),
			Title:    fmt.Sprintf("%s Individual Income Tax Return (%d)", sn, year),
			Status:   "estimated",
			Lines: []TaxFormLine{
				{Line: "1", Label: "Federal AGI allocated to state", Amount: 0, Source: "estimated"},
				{Line: "2", Label: "State additions / subtractions (529, retirement, etc.)", Amount: 0, Source: "estimated"},
				{Line: "3", Label: "State taxable income", Amount: 0, Source: "estimated"},
				{Line: "4", Label: "State income tax", Amount: 0, Source: "estimated"},
				{Line: "5", Label: "State tax withheld (W-2 Box 17) & estimated payments", Amount: 0, Source: "estimated"},
				{Line: "6", Label: "Estimated State Refund / (Owed)", Amount: 0, Source: "estimated"},
			},
		},
	}
}

// ApplyTaxCPAActions applies structured AI CPA mutations deterministically to a TaxYearWorkspaceBundle.
func ApplyTaxCPAActions(b *TaxYearWorkspaceBundle, actions []TaxCPAAction) []string {
	applied := make([]string, 0, len(actions))
	nowISO := time.Now().UTC().Format(time.RFC3339)

	for _, act := range actions {
		kind := strings.ToLower(strings.TrimSpace(act.Type))
		p := act.Payload
		if p == nil {
			p = map[string]any{}
		}
		switch kind {
		case "upsert_home_card":
			id := strings.TrimSpace(toString(p["id"]))
			title := strings.TrimSpace(toString(p["title"]))
			if id == "" && title == "" {
				continue
			}
			if id == "" {
				id = "card_" + strings.ToLower(reBadNameChars.ReplaceAllString(title, "_"))
			}
			card := TaxHomeCard{
				ID:        id,
				Title:     title,
				Kind:      strings.TrimSpace(toString(p["kind"])),
				Summary:   strings.TrimSpace(toString(p["summary"])),
				UpdatedAt: nowISO,
			}
			if card.Kind == "" {
				card.Kind = "custom"
			}
			if rawM, ok := p["metrics"].([]any); ok {
				for _, rm := range rawM {
					if mm, ok := rm.(map[string]any); ok {
						card.Metrics = append(card.Metrics, TaxHomeCardMetric{
							Label: strings.TrimSpace(toString(mm["label"])),
							Value: strings.TrimSpace(toString(mm["value"])),
							Tone:  strings.TrimSpace(toString(mm["tone"])),
						})
					}
				}
			}
			if rawI, ok := p["items"].([]any); ok {
				for _, ri := range rawI {
					if s := strings.TrimSpace(toString(ri)); s != "" {
						card.Items = append(card.Items, s)
					}
				}
			}
			replaced := false
			for i := range b.HomeCards {
				if b.HomeCards[i].ID == card.ID {
					b.HomeCards[i] = card
					replaced = true
					break
				}
			}
			if !replaced {
				b.HomeCards = append(b.HomeCards, card)
			}
			applied = append(applied, fmt.Sprintf("Updated Home card: %s", card.Title))

		case "remove_home_card":
			id := strings.TrimSpace(toString(p["id"]))
			if id == "" {
				continue
			}
			next := make([]TaxHomeCard, 0, len(b.HomeCards))
			for _, c := range b.HomeCards {
				if c.ID != id {
					next = append(next, c)
				}
			}
			b.HomeCards = next
			applied = append(applied, fmt.Sprintf("Removed Home card: %s", id))

		case "upsert_federal_form":
			fc := strings.TrimSpace(toString(p["form_code"]))
			if fc == "" {
				continue
			}
			var form TaxFormDTO
			if rawB, err := json.Marshal(p); err == nil {
				_ = json.Unmarshal(rawB, &form)
			}
			if form.Status == "" {
				form.Status = "estimated"
			}
			replaced := false
			for i := range b.FederalForms {
				if strings.EqualFold(b.FederalForms[i].FormCode, fc) {
					b.FederalForms[i] = form
					replaced = true
					break
				}
			}
			if !replaced {
				b.FederalForms = append(b.FederalForms, form)
			}
			applied = append(applied, fmt.Sprintf("Updated Federal %s", fc))

		case "update_federal_line":
			fc := strings.TrimSpace(toString(p["form_code"]))
			if fc == "" {
				fc = "1040"
			}
			lineNo := strings.TrimSpace(toString(p["line"]))
			if lineNo == "" {
				continue
			}
			amt := round2(toFloat(p["amount"]))
			src := strings.ToLower(strings.TrimSpace(toString(p["source"])))
			if src != "verified" {
				src = "estimated"
			}
			label := strings.TrimSpace(toString(p["label"]))
			notes := strings.TrimSpace(toString(p["notes"]))
			docRef := strings.TrimSpace(toString(p["doc_ref"]))

			formIdx := -1
			for i := range b.FederalForms {
				if strings.EqualFold(b.FederalForms[i].FormCode, fc) {
					formIdx = i
					break
				}
			}
			if formIdx < 0 {
				b.FederalForms = append(b.FederalForms, TaxFormDTO{
					FormCode: fc,
					Title:    fc,
					Status:   src,
				})
				formIdx = len(b.FederalForms) - 1
			}
			lineFound := false
			for j := range b.FederalForms[formIdx].Lines {
				if strings.EqualFold(b.FederalForms[formIdx].Lines[j].Line, lineNo) {
					b.FederalForms[formIdx].Lines[j].Amount = amt
					b.FederalForms[formIdx].Lines[j].Source = src
					if label != "" {
						b.FederalForms[formIdx].Lines[j].Label = label
					}
					if notes != "" {
						b.FederalForms[formIdx].Lines[j].Notes = notes
					}
					if docRef != "" {
						b.FederalForms[formIdx].Lines[j].DocRef = docRef
					}
					lineFound = true
					break
				}
			}
			if !lineFound {
				if label == "" {
					label = "Line " + lineNo
				}
				b.FederalForms[formIdx].Lines = append(b.FederalForms[formIdx].Lines, TaxFormLine{
					Line: lineNo, Label: label, Amount: amt, Source: src, DocRef: docRef, Notes: notes,
				})
			}
			applied = append(applied, fmt.Sprintf("Updated %s Line %s (%s)", fc, lineNo, fmtFlowDollar(amt)))

		case "set_federal_verified":
			b.FederalVerified = toBool(p["verified"])
			applied = append(applied, fmt.Sprintf("Set Federal verified=%v", b.FederalVerified))

		case "upsert_state":
			sc := strings.ToUpper(strings.TrimSpace(toString(p["state_code"])))
			if len(sc) != 2 {
				continue
			}
			sn := strings.TrimSpace(toString(p["state_name"]))
			if sn == "" {
				sn = usStateNames[sc]
			}
			rt := strings.ToLower(strings.TrimSpace(toString(p["residency_type"])))
			if rt != "full_year" && rt != "part_year" && rt != "non_resident" {
				rt = "full_year"
			}
			var forms []TaxFormDTO
			if rawF, ok := p["forms"]; ok && rawF != nil {
				if rawB, err := json.Marshal(rawF); err == nil {
					_ = json.Unmarshal(rawB, &forms)
				}
			}
			replaced := false
			for i := range b.States {
				if strings.EqualFold(b.States[i].StateCode, sc) {
					b.States[i].StateName = sn
					b.States[i].ResidencyType = rt
					if sd := strings.TrimSpace(toString(p["start_date"])); sd != "" {
						b.States[i].StartDate = sd
					}
					if ed := strings.TrimSpace(toString(p["end_date"])); ed != "" {
						b.States[i].EndDate = ed
					}
					if _, hasEst := p["is_estimated_dates"]; hasEst {
						b.States[i].IsEstimatedDates = toBool(p["is_estimated_dates"])
					}
					if _, hasTR := p["target_refund"]; hasTR {
						b.States[i].TargetRefund = round2(toFloat(p["target_refund"]))
					}
					if _, hasVer := p["verified"]; hasVer {
						b.States[i].Verified = toBool(p["verified"])
					}
					if len(forms) > 0 {
						b.States[i].Forms = forms
					}
					replaced = true
					break
				}
			}
			if !replaced {
				if len(forms) == 0 {
					forms = DefaultStateForms(b.TaxYear, sc, sn)
				}
				tr := b.TargetStateRefund
				if _, hasTR := p["target_refund"]; hasTR {
					tr = round2(toFloat(p["target_refund"]))
				}
				isEst := true
				if _, hasEst := p["is_estimated_dates"]; hasEst {
					isEst = toBool(p["is_estimated_dates"])
				}
				b.States = append(b.States, TaxYearStateDTO{
					StateCode:        sc,
					StateName:        sn,
					ResidencyType:    rt,
					StartDate:        strings.TrimSpace(toString(p["start_date"])),
					EndDate:          strings.TrimSpace(toString(p["end_date"])),
					IsEstimatedDates: isEst,
					TargetRefund:     tr,
					Forms:            forms,
					Verified:         toBool(p["verified"]),
					SortOrder:        len(b.States),
				})
			}
			applied = append(applied, fmt.Sprintf("Updated State return: %s (%s)", sc, rt))

		case "remove_state":
			sc := strings.ToUpper(strings.TrimSpace(toString(p["state_code"])))
			if sc == "" {
				continue
			}
			next := make([]TaxYearStateDTO, 0, len(b.States))
			for _, st := range b.States {
				if !strings.EqualFold(st.StateCode, sc) {
					next = append(next, st)
				}
			}
			b.States = next
			applied = append(applied, fmt.Sprintf("Removed State return: %s", sc))

		case "update_about":
			if v, ok := p["about_narrative"]; ok {
				b.AboutNarrative = strings.TrimSpace(toString(v))
			}
			if v, ok := p["filing_status"]; ok {
				b.FilingStatus = NormalizeTaxFilingStatus(toString(v), b.FilingStatus)
			}
			if v, ok := p["dependents_count"]; ok {
				if dc := int(toInt64(v)); dc >= 0 {
					b.DependentsCount = dc
				}
			}
			if v, ok := p["target_federal_refund"]; ok {
				b.TargetFederalRefund = round2(toFloat(v))
			}
			if v, ok := p["target_state_refund"]; ok {
				b.TargetStateRefund = round2(toFloat(v))
			}
			if v, ok := p["never_owe"]; ok {
				b.NeverOwe = toBool(v)
			}
			applied = append(applied, "Updated About & Tax Targets")

		case "upsert_life_event":
			ev := TaxLifeEvent{
				ID:          strings.TrimSpace(toString(p["id"])),
				Type:        strings.ToLower(strings.TrimSpace(toString(p["type"]))),
				Title:       strings.TrimSpace(toString(p["title"])),
				Date:        strings.TrimSpace(toString(p["date"])),
				IsEstimated: toBool(p["is_estimated"]),
				FromState:   strings.ToUpper(strings.TrimSpace(toString(p["from_state"]))),
				ToState:     strings.ToUpper(strings.TrimSpace(toString(p["to_state"]))),
				Notes:       strings.TrimSpace(toString(p["notes"])),
			}
			if ev.Title == "" {
				continue
			}
			if ev.ID == "" {
				ev.ID = fmt.Sprintf("ev_%d", time.Now().UnixNano())
			}
			if ev.Type == "" {
				ev.Type = "other"
			}
			replaced := false
			for i := range b.LifeEvents {
				if b.LifeEvents[i].ID == ev.ID {
					b.LifeEvents[i] = ev
					replaced = true
					break
				}
			}
			if !replaced {
				b.LifeEvents = append(b.LifeEvents, ev)
			}
			applied = append(applied, fmt.Sprintf("Recorded life event: %s", ev.Title))

		case "upsert_required_document":
			title := strings.TrimSpace(toString(p["title"]))
			if title == "" {
				continue
			}
			dt := strings.ToLower(strings.TrimSpace(toString(p["doc_type"])))
			if !validTaxDocTypes[dt] {
				dt = "other"
			}
			sc := strings.ToLower(strings.TrimSpace(toString(p["scope"])))
			if sc != "federal" && sc != "state" && sc != "both" {
				sc = "both"
			}
			dup := false
			for _, d := range b.Documents {
				if strings.EqualFold(d.Title, title) && d.DocType == dt {
					dup = true
					break
				}
			}
			if !dup {
				b.Documents = append(b.Documents, TaxDocumentDTO{
					DocType:    dt,
					Title:      title,
					IssuerName: strings.TrimSpace(toString(p["issuer_name"])),
					Scope:      sc,
					StateCode:  strings.ToUpper(strings.TrimSpace(toString(p["state_code"]))),
					Required:   true,
					Status:     "missing",
					Notes:      strings.TrimSpace(toString(p["notes"])),
				})
				applied = append(applied, fmt.Sprintf("Added required tax doc: %s", title))
			}

		case "set_w4_recommendations":
			b.W4Recommendations = p
			applied = append(applied, "Updated W-4 withholding recommendations")
		}
	}
	return applied
}

// BuildTaxTXFExport generates a standards-compliant TurboTax Desktop V042 .TXF file from Federal forms.
func BuildTaxTXFExport(year int, forms []TaxFormDTO) string {
	var sb strings.Builder
	sb.WriteString("V042\r\n")
	sb.WriteString("AHousehold Budget AI CPA\r\n")
	sb.WriteString(fmt.Sprintf("D%s\r\n", time.Now().UTC().Format("01/02/2006")))
	sb.WriteString("^\r\n")

	// Standard IRS TXF category reference numbers for common Form 1040 & Schedule lines
	txfCodeFor := func(formCode, line string) string {
		fc := strings.ToUpper(strings.TrimSpace(formCode))
		ln := strings.ToLower(strings.TrimSpace(line))
		switch {
		case fc == "1040" && (ln == "1a" || ln == "1z"):
			return "460" // W-2 Salary/Wages
		case fc == "1040" && ln == "25a":
			return "461" // Federal tax withheld W-2
		case (fc == "1040" && ln == "2b") || (strings.Contains(fc, "SCHEDULE B") && ln == "4"):
			return "287" // Schedule B Interest income
		case (fc == "1040" && ln == "3b") || (strings.Contains(fc, "SCHEDULE B") && ln == "6"):
			return "286" // Schedule B Dividend income
		case strings.Contains(fc, "SCHEDULE A") && (ln == "8a" || ln == "8"):
			return "283" // Home mortgage interest (Form 1098)
		case strings.Contains(fc, "SCHEDULE A") && (ln == "5e" || ln == "5b"):
			return "276" // Real estate / SALT taxes
		case strings.Contains(fc, "SCHEDULE A") && (ln == "11" || ln == "12"):
			return "280" // Charitable cash contributions
		case strings.Contains(fc, "8889"):
			return "521" // HSA contributions
		case strings.Contains(fc, "SCHEDULE D") || (fc == "1040" && ln == "7"):
			return "323" // Capital gain/loss
		default:
			return "261" // General miscellaneous tax item
		}
	}

	for _, f := range forms {
		for _, ln := range f.Lines {
			if math.Abs(ln.Amount) < 0.005 {
				continue
			}
			code := txfCodeFor(f.FormCode, ln.Line)
			desc := strings.ReplaceAll(fmt.Sprintf("%d %s Line %s: %s (%s)", year, f.FormCode, ln.Line, ln.Label, ln.Source), "\n", " ")
			sb.WriteString("TD\r\n")
			sb.WriteString(fmt.Sprintf("N%s\r\n", code))
			sb.WriteString("C1\r\n")
			sb.WriteString("L1\r\n")
			sb.WriteString(fmt.Sprintf("$%.2f\r\n", ln.Amount))
			sb.WriteString(fmt.Sprintf("X%s\r\n", desc))
			sb.WriteString("^\r\n")
		}
	}
	return sb.String()
}

// ---------------------------------------------------------------------------
// HTTP Route Registration & Handlers
// ---------------------------------------------------------------------------

func (d *Domain) registerTaxesCPARoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/taxes/years", d.authWrap(d.handleListTaxYears))
	mux.Handle("POST /api/taxes/years", d.authWrap(d.handleCreateTaxYear))
	mux.Handle("GET /api/taxes/{year}", d.authWrap(d.handleGetTaxYear))
	mux.Handle("PATCH /api/taxes/{year}", d.authWrap(d.handleUpdateTaxYear))

	mux.Handle("POST /api/taxes/{year}/states", d.authWrap(d.handleUpsertTaxYearState))
	mux.Handle("PUT /api/taxes/{year}/states/{code}", d.authWrap(d.handleUpsertTaxYearState))
	mux.Handle("DELETE /api/taxes/{year}/states/{code}", d.authWrap(d.handleDeleteTaxYearState))

	mux.Handle("POST /api/taxes/{year}/documents/scan-accounts", d.authWrap(d.handleScanAccountsForTaxDocs))
	mux.Handle("POST /api/taxes/{year}/documents", d.authWrap(d.handleCreateOrUploadTaxDoc))
	mux.Handle("POST /api/taxes/{year}/documents/{id}/upload", d.authWrap(d.handleUploadExistingTaxDoc))
	mux.Handle("PATCH /api/taxes/{year}/documents/{id}", d.authWrap(d.handleUpdateTaxDoc))
	mux.Handle("DELETE /api/taxes/{year}/documents/{id}", d.authWrap(d.handleDeleteTaxDoc))

	mux.Handle("POST /api/taxes/{year}/chat", d.authWrap(d.handleTaxCPAChat))
	mux.Handle("GET /api/taxes/{year}/export/txf", d.authWrap(d.handleExportTaxTXF))
	mux.Handle("GET /api/taxes/{year}/export/packet", d.authWrap(d.handleExportTaxPacket))
}

func (d *Domain) taxScopePredicate(alias, hhParam, uidParam string) string {
	return fmt.Sprintf(
		"((%s > 0 AND %s.household_id = %s) OR (%s = 0 AND %s.household_id IS NULL AND (%s = '' OR %s.owner_user_id::text = %s OR %s.owner_user_id IS NULL)))",
		hhParam, alias, hhParam,
		hhParam, alias, uidParam, alias, uidParam, alias,
	)
}

func (d *Domain) ensureDefaultTaxYears(ctx context.Context, scope HouseholdScope) error {
	pred := d.taxScopePredicate("ty", "$1", "$2")
	var cnt int
	if err := d.db.QueryRow(ctx, `SELECT COUNT(*) FROM fin.tax_years ty WHERE `+pred, scope.HouseholdID, scope.UserID).Scan(&cnt); err != nil {
		return err
	}
	if cnt > 0 {
		return nil
	}

	// Auto-seed 2026 (preparing) and 2027 (planning) on first visit
	var hhArg any
	if scope.HouseholdID > 0 {
		hhArg = scope.HouseholdID
	}
	var uidArg any
	if scope.UserID != "" {
		uidArg = scope.UserID
	}

	for _, seed := range []struct {
		year   int
		status string
	}{{2026, "preparing"}, {2027, "planning"}} {
		cardsJSON, _ := json.Marshal(DefaultTaxHomeCards(seed.year, 1000, 500))
		formsJSON, _ := json.Marshal(DefaultFederalForms(seed.year))
		_, err := d.db.Exec(ctx, `
			INSERT INTO fin.tax_years (
				household_id, owner_user_id, tax_year, status, filing_status,
				target_federal_refund, target_state_refund, never_owe,
				home_cards, federal_forms
			)
			VALUES ($1, NULLIF($2, '')::uuid, $3, $4, 'mfj', 1000, 500, TRUE, $5::jsonb, $6::jsonb)
			ON CONFLICT DO NOTHING
		`, hhArg, toString(uidArg), seed.year, seed.status, string(cardsJSON), string(formsJSON))
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *Domain) loadTaxYearByNumber(ctx context.Context, scope HouseholdScope, year int) (map[string]any, error) {
	pred := d.taxScopePredicate("ty", "$1", "$2")
	return queryRowMap(ctx, d.db, `
		SELECT ty.* FROM fin.tax_years ty
		WHERE `+pred+` AND ty.tax_year = $3
		LIMIT 1
	`, scope.HouseholdID, scope.UserID, year)
}

func (d *Domain) loadStatesForTaxYear(ctx context.Context, taxYearID int64) ([]TaxYearStateDTO, error) {
	rows, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.tax_year_states
		WHERE tax_year_id = $1
		ORDER BY sort_order ASC, state_code ASC
	`, taxYearID)
	if err != nil {
		return nil, err
	}
	out := make([]TaxYearStateDTO, 0, len(rows))
	for _, r := range rows {
		var forms []TaxFormDTO
		if b, mErr := json.Marshal(r["forms"]); mErr == nil {
			_ = json.Unmarshal(b, &forms)
		}
		if forms == nil {
			forms = []TaxFormDTO{}
		}
		out = append(out, TaxYearStateDTO{
			ID:               toInt64(r["id"]),
			TaxYearID:        toInt64(r["tax_year_id"]),
			StateCode:        strings.ToUpper(strings.TrimSpace(toString(r["state_code"]))),
			StateName:        toString(r["state_name"]),
			ResidencyType:    toString(r["residency_type"]),
			StartDate:        formatDateOnly(r["start_date"]),
			EndDate:          formatDateOnly(r["end_date"]),
			IsEstimatedDates: toBool(r["is_estimated_dates"]),
			TargetRefund:     round2(toFloat(r["target_refund"])),
			Forms:            forms,
			Verified:         toBool(r["verified"]),
			SortOrder:        int(toInt64(r["sort_order"])),
		})
	}
	return out, nil
}

func (d *Domain) loadDocumentsForTaxYear(ctx context.Context, taxYearID int64) ([]TaxDocumentDTO, error) {
	rows, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.tax_cpa_documents
		WHERE tax_year_id = $1
		ORDER BY required DESC,
		         (CASE status WHEN 'missing' THEN 0 WHEN 'uploaded' THEN 1 WHEN 'parsed' THEN 2 ELSE 3 END),
		         doc_type ASC, id ASC
	`, taxYearID)
	if err != nil {
		return nil, err
	}
	out := make([]TaxDocumentDTO, 0, len(rows))
	for _, r := range rows {
		var acctPtr *int64
		if r["account_id"] != nil {
			v := toInt64(r["account_id"])
			acctPtr = &v
		}
		var ext map[string]any
		if b, mErr := json.Marshal(r["extracted_data"]); mErr == nil {
			_ = json.Unmarshal(b, &ext)
		}
		out = append(out, TaxDocumentDTO{
			ID:            toInt64(r["id"]),
			TaxYearID:     toInt64(r["tax_year_id"]),
			DocType:       toString(r["doc_type"]),
			Title:         toString(r["title"]),
			IssuerName:    toString(r["issuer_name"]),
			AccountID:     acctPtr,
			Scope:         toString(r["scope"]),
			StateCode:     toString(r["state_code"]),
			Required:      toBool(r["required"]),
			Status:        toString(r["status"]),
			FileName:      toString(r["file_name"]),
			MimeType:      toString(r["mime_type"]),
			ExtractedData: ext,
			Notes:         toString(r["notes"]),
			UpdatedAt:     toString(r["updated_at"]),
		})
	}
	return out, nil
}

func formatDateOnly(v any) string {
	s := strings.TrimSpace(toString(v))
	if len(s) >= 10 {
		return s[:10]
	}
	return ""
}

func parseTaxYearPath(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.PathValue("year"))
	n, err := strconv.Atoi(raw)
	if err != nil || n < 2000 || n > 2100 {
		return 0, errors.New("invalid tax year (expected 2000..2100)")
	}
	return n, nil
}

func (d *Domain) handleListTaxYears(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	if err := d.ensureDefaultTaxYears(ctx, scope); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	pred := d.taxScopePredicate("ty", "$1", "$2")
	rows, err := queryRowsMaps(ctx, d.db, `
		SELECT ty.id, ty.tax_year, ty.status, ty.filed_at, ty.filing_status,
		       ty.dependents_count, ty.target_federal_refund, ty.target_state_refund,
		       ty.never_owe, ty.federal_verified
		FROM fin.tax_years ty
		WHERE `+pred+`
		ORDER BY ty.tax_year DESC
	`, scope.HouseholdID, scope.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	summaries := make([]TaxYearSummary, 0, len(rows))
	for _, r := range rows {
		tid := toInt64(r["id"])
		states, _ := d.loadStatesForTaxYear(ctx, tid)
		docs, _ := d.loadDocumentsForTaxYear(ctx, tid)
		ver := ComputeTaxYearVerification(toBool(r["federal_verified"]), states, docs)
		summaries = append(summaries, TaxYearSummary{
			ID:                  tid,
			TaxYear:             int(toInt64(r["tax_year"])),
			Status:              toString(r["status"]),
			FiledAt:             toString(r["filed_at"]),
			FilingStatus:        toString(r["filing_status"]),
			DependentsCount:     int(toInt64(r["dependents_count"])),
			TargetFederalRefund: round2(toFloat(r["target_federal_refund"])),
			TargetStateRefund:   round2(toFloat(r["target_state_refund"])),
			NeverOwe:            toBool(r["never_owe"]),
			FederalVerified:     toBool(r["federal_verified"]),
			Verification:        ver,
		})
	}

	defaultYear := SelectDefaultTaxYear(summaries, time.Now().UTC())
	apiKey, _ := d.resolveGeminiConfig(ctx)

	writeJSON(w, http.StatusOK, map[string]any{
		"years":        summaries,
		"default_year": defaultYear,
		"ai_enabled":   ai.IsConfigured(apiKey),
	})
}

func (d *Domain) handleCreateTaxYear(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	yr := mapInt(body, "tax_year", 0)
	if yr < 2000 || yr > 2100 {
		writeErr(w, http.StatusBadRequest, "tax_year must be between 2000 and 2100")
		return
	}
	filingStatus := NormalizeTaxFilingStatus(mapString(body, "filing_status", "mfj"), "mfj")
	status := strings.ToLower(strings.TrimSpace(mapString(body, "status", "planning")))
	if status != "planning" && status != "preparing" && status != "filed" {
		status = "planning"
	}

	var hhArg any
	if scope.HouseholdID > 0 {
		hhArg = scope.HouseholdID
	}
	cardsJSON, _ := json.Marshal(DefaultTaxHomeCards(yr, 1000, 500))
	formsJSON, _ := json.Marshal(DefaultFederalForms(yr))

	row, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.tax_years (
			household_id, owner_user_id, tax_year, status, filing_status,
			target_federal_refund, target_state_refund, never_owe,
			home_cards, federal_forms
		)
		VALUES ($1, NULLIF($2, '')::uuid, $3, $4, $5, 1000, 500, TRUE, $6::jsonb, $7::jsonb)
		RETURNING *
	`, hhArg, scope.UserID, yr, status, filingStatus, string(cardsJSON), string(formsJSON))
	if err != nil {
		if alIsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, fmt.Sprintf("Tax year %d already exists", yr))
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"year": row})
}

func (d *Domain) buildTaxYearResponse(ctx context.Context, scope HouseholdScope, yearRow map[string]any) (map[string]any, error) {
	tid := toInt64(yearRow["id"])
	states, err := d.loadStatesForTaxYear(ctx, tid)
	if err != nil {
		return nil, err
	}
	docs, err := d.loadDocumentsForTaxYear(ctx, tid)
	if err != nil {
		return nil, err
	}
	messages, err := queryRowsMaps(ctx, d.db, `
		SELECT id, tax_year_id, user_id, role, content, actions_applied, created_at
		FROM fin.tax_ai_messages
		WHERE tax_year_id = $1
		ORDER BY created_at ASC, id ASC
		LIMIT 120
	`, tid)
	if err != nil {
		messages = []map[string]any{}
	}
	ver := ComputeTaxYearVerification(toBool(yearRow["federal_verified"]), states, docs)
	apiKey, _ := d.resolveGeminiConfig(ctx)

	return map[string]any{
		"year":         yearRow,
		"states":       states,
		"documents":    docs,
		"messages":     messages,
		"verification": ver,
		"ai_enabled":   ai.IsConfigured(apiKey),
	}, nil
}

func (d *Domain) handleGetTaxYear(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	_ = d.ensureDefaultTaxYears(ctx, scope)

	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Tax year not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) handleUpdateTaxYear(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Tax year not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	tid := toInt64(yearRow["id"])

	raw, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	sets := make([]string, 0, 12)
	args := make([]any, 0, 13)
	addSet := func(col string, val any) {
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	addJSONSet := func(col string, val any) {
		b, _ := json.Marshal(val)
		args = append(args, string(b))
		sets = append(sets, fmt.Sprintf("%s = $%d::jsonb", col, len(args)))
	}

	if v, ok := raw["status"]; ok {
		s := strings.ToLower(strings.TrimSpace(toString(v)))
		if s != "planning" && s != "preparing" && s != "filed" {
			writeErr(w, http.StatusBadRequest, "status must be planning, preparing, or filed")
			return
		}
		addSet("status", s)
		if s == "filed" {
			sets = append(sets, "filed_at = COALESCE(filed_at, NOW())")
		} else {
			sets = append(sets, "filed_at = NULL")
		}
	}
	if v, ok := raw["filing_status"]; ok {
		existingFS := toString(yearRow["filing_status"])
		fs := NormalizeTaxFilingStatus(toString(v), existingFS)
		addSet("filing_status", fs)
	}
	if v, ok := raw["dependents_count"]; ok {
		dc := int(toInt64(v))
		if dc < 0 {
			dc = 0
		}
		addSet("dependents_count", dc)
	}
	if v, ok := raw["target_federal_refund"]; ok {
		addSet("target_federal_refund", round2(toFloat(v)))
	}
	if v, ok := raw["target_state_refund"]; ok {
		addSet("target_state_refund", round2(toFloat(v)))
	}
	if v, ok := raw["never_owe"]; ok {
		addSet("never_owe", toBool(v))
	}
	if v, ok := raw["about_narrative"]; ok {
		addSet("about_narrative", strings.TrimSpace(toString(v)))
	}
	if v, ok := raw["federal_verified"]; ok {
		addSet("federal_verified", toBool(v))
	}
	if v, ok := raw["life_events"]; ok {
		addJSONSet("life_events", v)
	}
	if v, ok := raw["home_cards"]; ok {
		addJSONSet("home_cards", v)
	}
	if v, ok := raw["federal_forms"]; ok {
		addJSONSet("federal_forms", v)
	}
	if v, ok := raw["w4_recommendations"]; ok {
		addJSONSet("w4_recommendations", v)
	}

	if len(sets) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}

	sets = append(sets, "updated_at = NOW()")
	args = append(args, tid)
	updated, err := queryRowMap(ctx, d.db,
		fmt.Sprintf("UPDATE fin.tax_years SET %s WHERE id = $%d RETURNING *", strings.Join(sets, ", "), len(args)),
		args...,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	payload, err := d.buildTaxYearResponse(ctx, scope, updated)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) handleUpsertTaxYearState(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	tid := toInt64(yearRow["id"])

	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	sc := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
	if sc == "" {
		sc = strings.ToUpper(strings.TrimSpace(mapString(body, "state_code", "")))
	}
	if len(sc) != 2 {
		writeErr(w, http.StatusBadRequest, "state_code must be a 2-letter US state code")
		return
	}
	sn := strings.TrimSpace(mapString(body, "state_name", ""))
	if sn == "" {
		sn = usStateNames[sc]
	}
	if sn == "" {
		sn = sc
	}
	rt := strings.ToLower(strings.TrimSpace(mapString(body, "residency_type", "full_year")))
	if rt != "full_year" && rt != "part_year" && rt != "non_resident" {
		writeErr(w, http.StatusBadRequest, "residency_type must be full_year, part_year, or non_resident")
		return
	}
	startStr := strings.TrimSpace(mapString(body, "start_date", ""))
	endStr := strings.TrimSpace(mapString(body, "end_date", ""))
	isEst := true
	if v, ok := body["is_estimated_dates"]; ok {
		isEst = toBool(v)
	}
	targetRef := round2(toFloat(yearRow["target_state_refund"]))
	if v, ok := body["target_refund"]; ok {
		targetRef = round2(toFloat(v))
	}
	verified := toBool(body["verified"])
	sortOrder := mapInt(body, "sort_order", 0)

	var formsJSON string
	if rawF, ok := body["forms"]; ok && rawF != nil {
		b, _ := json.Marshal(rawF)
		formsJSON = string(b)
	} else {
		b, _ := json.Marshal(DefaultStateForms(yr, sc, sn))
		formsJSON = string(b)
	}

	_, err = d.db.Exec(ctx, `
		INSERT INTO fin.tax_year_states (
			tax_year_id, state_code, state_name, residency_type,
			start_date, end_date, is_estimated_dates, target_refund,
			forms, verified, sort_order
		)
		VALUES (
			$1, $2, $3, $4,
			NULLIF($5, '')::date, NULLIF($6, '')::date, $7, $8,
			$9::jsonb, $10, $11
		)
		ON CONFLICT (tax_year_id, state_code) DO UPDATE SET
			state_name = EXCLUDED.state_name,
			residency_type = EXCLUDED.residency_type,
			start_date = EXCLUDED.start_date,
			end_date = EXCLUDED.end_date,
			is_estimated_dates = EXCLUDED.is_estimated_dates,
			target_refund = EXCLUDED.target_refund,
			forms = EXCLUDED.forms,
			verified = EXCLUDED.verified,
			sort_order = EXCLUDED.sort_order,
			updated_at = NOW()
	`, tid, sc, sn, rt, startStr, endStr, isEst, targetRef, formsJSON, verified, sortOrder)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) handleDeleteTaxYearState(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sc := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	_, _ = d.db.Exec(ctx, `DELETE FROM fin.tax_year_states WHERE tax_year_id = $1 AND state_code = $2`, toInt64(yearRow["id"]), sc)
	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) handleScanAccountsForTaxDocs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	tid := toInt64(yearRow["id"])

	acctRows, _ := queryRowsMaps(ctx, d.db, `
		SELECT a.id, a.name, a.account_type, COALESCE(i.name, 'Manual') AS institution_name
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = TRUE AND `+accountVisibleSQL("a", "$1", "$2")+`
		ORDER BY a.account_type, a.name
	`, scope.UserID, scope.HouseholdID)
	incomesRows, _ := queryRowsMaps(ctx, d.db, `SELECT id, name FROM fin.income_sources WHERE is_active = TRUE ORDER BY id ASC`)

	acctSeeds := make([]TaxAccountSeed, 0, len(acctRows))
	for _, a := range acctRows {
		acctSeeds = append(acctSeeds, TaxAccountSeed{
			ID:              toInt64(a["id"]),
			Name:            toString(a["name"]),
			InstitutionName: toString(a["institution_name"]),
			AccountType:     toString(a["account_type"]),
		})
	}
	incSeeds := make([]TaxIncomeSeed, 0, len(incomesRows))
	for _, inc := range incomesRows {
		incSeeds = append(incSeeds, TaxIncomeSeed{ID: toInt64(inc["id"]), Name: toString(inc["name"])})
	}

	existingDocs, _ := d.loadDocumentsForTaxYear(ctx, tid)
	newDocs := GenerateRequiredTaxDocsFromAccounts(acctSeeds, incSeeds, existingDocs)

	var hhArg any
	if scope.HouseholdID > 0 {
		hhArg = scope.HouseholdID
	}
	added := 0
	for _, nd := range newDocs {
		_, iErr := d.db.Exec(ctx, `
			INSERT INTO fin.tax_cpa_documents (
				tax_year_id, household_id, doc_type, title, issuer_name,
				account_id, scope, state_code, required, status, notes
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, TRUE, 'missing', $9)
		`, tid, hhArg, nd.DocType, nd.Title, nd.IssuerName, nd.AccountID, nd.Scope, nd.StateCode, nd.Notes)
		if iErr == nil {
			added++
		}
	}

	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	payload["added_count"] = added
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) handleCreateOrUploadTaxDoc(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	tid := toInt64(yearRow["id"])
	var hhArg any
	if scope.HouseholdID > 0 {
		hhArg = scope.HouseholdID
	}

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
		if err := r.ParseMultipartForm(25 << 20); err != nil {
			writeErr(w, http.StatusBadRequest, "Expected multipart upload (max 25 MiB)")
			return
		}
		files := r.MultipartForm.File["files"]
		if len(files) == 0 {
			files = r.MultipartForm.File["file"]
		}
		if len(files) == 0 {
			writeErr(w, http.StatusBadRequest, "Select at least one file to upload")
			return
		}

		docTypeHint := strings.ToLower(strings.TrimSpace(r.FormValue("doc_type")))
		if !validTaxDocTypes[docTypeHint] {
			docTypeHint = "other"
		}
		scopeHint := strings.ToLower(strings.TrimSpace(r.FormValue("scope")))
		if scopeHint != "federal" && scopeHint != "state" && scopeHint != "both" {
			scopeHint = "both"
		}
		stateCodeHint := strings.ToUpper(strings.TrimSpace(r.FormValue("state_code")))

		uploadedCount := 0
		for _, fh := range files {
			f, fErr := fh.Open()
			if fErr != nil {
				continue
			}
			rawBytes, rErr := io.ReadAll(io.LimitReader(f, 20<<20))
			_ = f.Close()
			if rErr != nil || len(rawBytes) == 0 {
				continue
			}
			safeName := sanitizeUploadFilename(fh.Filename)
			mimeType := detectTaxDocMime(safeName, fh.Header.Get("Content-Type"))
			savedPath, sErr := d.saveTaxUploadFile(yr, safeName, rawBytes)
			if sErr != nil {
				writeErr(w, http.StatusInternalServerError, sErr.Error())
				return
			}
			title := strings.TrimSpace(r.FormValue("title"))
			if title == "" {
				title = safeName
			}
			var docID int64
			err := d.db.QueryRow(ctx, `
				INSERT INTO fin.tax_cpa_documents (
					tax_year_id, household_id, doc_type, title, issuer_name,
					scope, state_code, required, status, file_name, mime_type, file_path
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, TRUE, 'uploaded', $8, $9, $10)
				RETURNING id
			`, tid, hhArg, docTypeHint, title, strings.TrimSpace(r.FormValue("issuer_name")),
				scopeHint, stateCodeHint, safeName, mimeType, savedPath).Scan(&docID)
			if err != nil {
				continue
			}
			uploadedCount++
			d.parseTaxDocAndApplyLines(ctx, scope, yearRow, docID, safeName, mimeType, rawBytes)
		}

		refreshedYear, _ := d.loadTaxYearByNumber(ctx, scope, yr)
		if refreshedYear != nil {
			yearRow = refreshedYear
		}
		payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		payload["uploaded_count"] = uploadedCount
		writeJSON(w, http.StatusCreated, payload)
		return
	}

	// JSON creation of a manual required checklist item
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	title := strings.TrimSpace(mapString(body, "title", ""))
	if title == "" {
		writeErr(w, http.StatusBadRequest, "title is required")
		return
	}
	dt := strings.ToLower(strings.TrimSpace(mapString(body, "doc_type", "other")))
	if !validTaxDocTypes[dt] {
		dt = "other"
	}
	sc := strings.ToLower(strings.TrimSpace(mapString(body, "scope", "both")))
	if sc != "federal" && sc != "state" && sc != "both" {
		sc = "both"
	}
	reqFlag := true
	if v, ok := body["required"]; ok {
		reqFlag = toBool(v)
	}
	_, err = d.db.Exec(ctx, `
		INSERT INTO fin.tax_cpa_documents (
			tax_year_id, household_id, doc_type, title, issuer_name,
			scope, state_code, required, status, notes
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'missing', $9)
	`, tid, hhArg, dt, title, strings.TrimSpace(mapString(body, "issuer_name", "")),
		sc, strings.ToUpper(strings.TrimSpace(mapString(body, "state_code", ""))), reqFlag,
		strings.TrimSpace(mapString(body, "notes", "")))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, payload)
}

func (d *Domain) handleUploadExistingTaxDoc(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	docID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid document id")
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	tid := toInt64(yearRow["id"])

	r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
	if err := r.ParseMultipartForm(25 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "Expected multipart file upload")
		return
	}
	file, fh, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Missing file field")
		return
	}
	rawBytes, rErr := io.ReadAll(io.LimitReader(file, 20<<20))
	_ = file.Close()
	if rErr != nil || len(rawBytes) == 0 {
		writeErr(w, http.StatusBadRequest, "Uploaded file is empty")
		return
	}

	safeName := sanitizeUploadFilename(fh.Filename)
	mimeType := detectTaxDocMime(safeName, fh.Header.Get("Content-Type"))
	savedPath, err := d.saveTaxUploadFile(yr, safeName, rawBytes)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	tag, err := d.db.Exec(ctx, `
		UPDATE fin.tax_cpa_documents
		SET status = 'uploaded', file_name = $1, mime_type = $2, file_path = $3, updated_at = NOW()
		WHERE id = $4 AND tax_year_id = $5
	`, safeName, mimeType, savedPath, docID, tid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		writeErr(w, http.StatusNotFound, "Tax document not found")
		return
	}

	d.parseTaxDocAndApplyLines(ctx, scope, yearRow, docID, safeName, mimeType, rawBytes)
	refreshedYear, _ := d.loadTaxYearByNumber(ctx, scope, yr)
	if refreshedYear != nil {
		yearRow = refreshedYear
	}
	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) handleUpdateTaxDoc(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	docID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid document id")
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	tid := toInt64(yearRow["id"])

	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	sets := make([]string, 0, 6)
	args := make([]any, 0, 8)
	addSet := func(col string, val any) {
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	if v, ok := body["status"]; ok {
		s := strings.ToLower(strings.TrimSpace(toString(v)))
		if s == "missing" || s == "uploaded" || s == "parsed" || s == "verified" {
			addSet("status", s)
		}
	}
	if v, ok := body["title"]; ok && strings.TrimSpace(toString(v)) != "" {
		addSet("title", strings.TrimSpace(toString(v)))
	}
	if v, ok := body["issuer_name"]; ok {
		addSet("issuer_name", strings.TrimSpace(toString(v)))
	}
	if v, ok := body["required"]; ok {
		addSet("required", toBool(v))
	}
	if v, ok := body["notes"]; ok {
		addSet("notes", strings.TrimSpace(toString(v)))
	}
	if len(sets) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	sets = append(sets, "updated_at = NOW()")
	args = append(args, docID, tid)
	_, err = d.db.Exec(ctx,
		fmt.Sprintf("UPDATE fin.tax_cpa_documents SET %s WHERE id = $%d AND tax_year_id = $%d", strings.Join(sets, ", "), len(args)-1, len(args)),
		args...,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) handleDeleteTaxDoc(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	docID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid document id")
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	_, _ = d.db.Exec(ctx, `DELETE FROM fin.tax_cpa_documents WHERE id = $1 AND tax_year_id = $2`, docID, toInt64(yearRow["id"]))
	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) saveTaxUploadFile(year int, safeName string, data []byte) (string, error) {
	dir := filepath.Join(d.uploadsDir, "taxes", strconv.Itoa(year))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	fname := fmt.Sprintf("%d_%s", time.Now().UTC().UnixNano(), safeName)
	fullPath := filepath.Join(dir, fname)
	if err := os.WriteFile(fullPath, data, 0o640); err != nil {
		return "", err
	}
	return fullPath, nil
}

func sanitizeUploadFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == "/" {
		return "tax-document.pdf"
	}
	clean := reBadNameChars.ReplaceAllString(base, "_")
	if len(clean) > 120 {
		clean = clean[:120]
	}
	return clean
}

func detectTaxDocMime(name, hdr string) string {
	h := strings.TrimSpace(hdr)
	if h != "" && h != "application/octet-stream" {
		return h
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".pdf":
		return "application/pdf"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".csv":
		return "text/csv"
	default:
		return "application/octet-stream"
	}
}

// parseTaxDocAndApplyLines uses pkg/ai (AI_PROVIDER=agy + Gemini fallback) to extract box values
// from uploaded W-2/1099/1098/5498 files and flip matching Federal/State lines from estimated -> verified.
func (d *Domain) parseTaxDocAndApplyLines(
	ctx context.Context,
	scope HouseholdScope,
	yearRow map[string]any,
	docID int64,
	fileName, mimeType string,
	rawBytes []byte,
) {
	apiKey, _ := d.resolveGeminiConfig(ctx)
	if !ai.IsConfigured(apiKey) {
		return
	}

	sysPrompt := `You are an expert CPA document parser. Extract structured tax box values from the uploaded tax document.
Return STRICT JSON:
{
  "doc_type": "w2|1099_int|1099_div|1099_b|1099_nec|1098|5498|529|childcare|prior_return|receipt|other",
  "issuer_name": "employer or institution name",
  "summary": "short 1-line summary",
  "boxes": { "box_1_wages": 0, "box_2_fed_withheld": 0, "box_17_state_withheld": 0 },
  "federal_line_updates": [
    { "form_code": "1040", "line": "1a", "label": "Total wages", "amount": 0 }
  ]
}`
	parts := []map[string]any{
		{"text": fmt.Sprintf("Parse tax document '%s' for tax year %d and extract exact box values.", fileName, toInt64(yearRow["tax_year"]))},
	}
	if strings.HasPrefix(mimeType, "text/") || strings.HasSuffix(strings.ToLower(fileName), ".csv") {
		parts = append(parts, map[string]any{"text": truncateStr(string(rawBytes), 12000)})
	} else if len(rawBytes) <= 10<<20 {
		parts = append(parts, map[string]any{
			"inline_data": map[string]any{
				"mime_type": mimeType,
				"data":      base64.StdEncoding.EncodeToString(rawBytes),
			},
		})
	}

	parsed, _, _, _, err := d.callGeminiRaw(ctx, sysPrompt, parts, false, true, 75*time.Second)
	if err != nil || parsed == nil {
		return
	}

	extractedJSON, _ := json.Marshal(parsed)
	detectedType := strings.ToLower(strings.TrimSpace(toString(parsed["doc_type"])))
	issuer := strings.TrimSpace(toString(parsed["issuer_name"]))
	summary := strings.TrimSpace(toString(parsed["summary"]))

	updateType := ""
	if validTaxDocTypes[detectedType] {
		updateType = detectedType
	}
	_, _ = d.db.Exec(ctx, `
		UPDATE fin.tax_cpa_documents
		SET status = 'parsed',
		    doc_type = COALESCE(NULLIF($1, ''), doc_type),
		    issuer_name = COALESCE(NULLIF($2, ''), issuer_name),
		    extracted_data = $3::jsonb,
		    notes = CASE WHEN $4 <> '' THEN $4 ELSE notes END,
		    updated_at = NOW()
		WHERE id = $5
	`, updateType, issuer, string(extractedJSON), summary, docID)

	// Flip matched Federal lines from estimated -> verified when AI returns exact verified box updates
	if rawUpdates, ok := parsed["federal_line_updates"].([]any); ok && len(rawUpdates) > 0 {
		var forms []TaxFormDTO
		if b, mErr := json.Marshal(yearRow["federal_forms"]); mErr == nil {
			_ = json.Unmarshal(b, &forms)
		}
		bundle := &TaxYearWorkspaceBundle{
			TaxYear:      int(toInt64(yearRow["tax_year"])),
			FederalForms: forms,
		}
		actions := make([]TaxCPAAction, 0, len(rawUpdates))
		for _, ru := range rawUpdates {
			if m, ok := ru.(map[string]any); ok {
				m["source"] = "verified"
				m["doc_ref"] = fileName
				actions = append(actions, TaxCPAAction{Type: "update_federal_line", Payload: m})
			}
		}
		if len(ApplyTaxCPAActions(bundle, actions)) > 0 {
			updatedFormsJSON, _ := json.Marshal(bundle.FederalForms)
			_, _ = d.db.Exec(ctx, `UPDATE fin.tax_years SET federal_forms = $1::jsonb, updated_at = NOW() WHERE id = $2`,
				string(updatedFormsJSON), toInt64(yearRow["id"]))
		}
	}
	_ = scope
}

// handleTaxCPAChat runs the year-scoped AI CPA Thread via pkg/ai (AI_PROVIDER=agy + Gemini fallback),
// feeding live household Budget context and applying structured CPA mutations transactionally.
func (d *Domain) handleTaxCPAChat(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	tid := toInt64(yearRow["id"])

	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	userMsg := strings.TrimSpace(mapString(body, "message", ""))
	if userMsg == "" {
		writeErr(w, http.StatusBadRequest, "message is required")
		return
	}

	// Build rich live household Budget + cross-year tax context (strictly respecting household visibility!)
	liveCtx := d.buildTaxCPAContextSnapshot(ctx, scope, yearRow)
	ctxJSON, _ := json.Marshal(liveCtx)

	sysPrompt := `You are an expert AI CPA & Tax Strategist embedded inside a household financial planning app.
Analyze the user's question alongside their live household Budget data (accounts, YTD income, transactions by category, assets/debts, retirement, budget items, prior/next tax years, uploaded tax docs, and life events).
Respect their Target Refund & Never-Owe guard (e.g. target Federal refund <= $1,000, never owe).

Return STRICT JSON:
{
  "reply": "Clear, structured CPA advice in concise markdown-friendly plain text.",
  "actions": [
    // OPTIONAL structured mutations to directly update the workspace:
    // { "type": "upsert_home_card", "payload": { "id": "...", "title": "...", "kind": "custom|refund_target|w4_advisor|opportunities", "summary": "...", "metrics": [{"label":"...","value":"...","tone":"pos|neg|warn|sky"}], "items": ["..."] } }
    // { "type": "remove_home_card", "payload": { "id": "..." } }
    // { "type": "update_federal_line", "payload": { "form_code": "1040", "line": "1a", "label": "...", "amount": 120000, "source": "estimated|verified", "notes": "..." } }
    // { "type": "upsert_federal_form", "payload": { "form_code": "Schedule A", "title": "...", "status": "estimated", "lines": [...] } }
    // { "type": "upsert_state", "payload": { "state_code": "CO", "state_name": "Colorado", "residency_type": "part_year", "start_date": "2027-01-01", "end_date": "2027-06-30", "is_estimated_dates": true, "target_refund": 500, "forms": [...] } }
    // { "type": "remove_state", "payload": { "state_code": "CO" } }
    // { "type": "update_about", "payload": { "about_narrative": "...", "target_federal_refund": 1000, "target_state_refund": 500, "never_owe": true } }
    // { "type": "upsert_life_event", "payload": { "type": "move", "title": "...", "date": "2027-07-01", "is_estimated": true, "from_state": "CO", "to_state": "WA", "notes": "..." } }
    // { "type": "upsert_required_document", "payload": { "doc_type": "w2", "title": "...", "issuer_name": "...", "scope": "both" } }
    // { "type": "set_w4_recommendations", "payload": { "summary": "...", "extra_withholding_per_paycheck": 0 } }
  ]
}`

	userPrompt := fmt.Sprintf("Active Tax Year: %d\nHousehold & Live Budget Context:\n%s\n\nUser Question / Instruction:\n%s", yr, string(ctxJSON), userMsg)

	// Persist user message first
	_, _ = d.db.Exec(ctx, `
		INSERT INTO fin.tax_ai_messages (tax_year_id, user_id, role, content)
		VALUES ($1, NULLIF($2, '')::uuid, 'user', $3)
	`, tid, scope.UserID, userMsg)

	// Call pkg/ai with strict per-year ThreadID ("tax-cpa-<year>") and per-user isolation
	cpaCtx := withAIThreadID(ctx, fmt.Sprintf("tax-cpa-%d", yr))
	parsed, rawText, aiErr := d.callGeminiJSON(cpaCtx, sysPrompt, userPrompt, "", nil, false)

	replyText := ""
	var actions []TaxCPAAction
	if aiErr != nil {
		replyText = fmt.Sprintf("AI CPA is temporarily unavailable (%s). Your manual edits, document checklist, and TXF exports remain fully available.", aiErr.Error())
	} else if parsed != nil {
		replyText = strings.TrimSpace(toString(parsed["reply"]))
		if rawAct, ok := parsed["actions"].([]any); ok && len(rawAct) > 0 {
			if b, mErr := json.Marshal(rawAct); mErr == nil {
				_ = json.Unmarshal(b, &actions)
			}
		}
	}
	if replyText == "" {
		replyText = strings.TrimSpace(rawText)
	}
	if replyText == "" {
		replyText = "Reviewed your tax workspace and live budget context. Let me know if you want me to adjust any Federal/State lines, W-4 withholding targets, or Home cards."
	}

	appliedSummary := []string{}
	if len(actions) > 0 {
		bundle := d.hydrateWorkspaceBundle(ctx, yearRow)
		appliedSummary = ApplyTaxCPAActions(bundle, actions)
		if len(appliedSummary) > 0 {
			_ = d.persistWorkspaceBundle(ctx, scope, tid, bundle)
		}
	}

	appliedJSON, _ := json.Marshal(appliedSummary)
	_, _ = d.db.Exec(ctx, `
		INSERT INTO fin.tax_ai_messages (tax_year_id, user_id, role, content, actions_applied)
		VALUES ($1, NULLIF($2, '')::uuid, 'assistant', $3, $4::jsonb)
	`, tid, scope.UserID, replyText, string(appliedJSON))

	refreshedYear, _ := d.loadTaxYearByNumber(ctx, scope, yr)
	if refreshedYear != nil {
		yearRow = refreshedYear
	}
	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	payload["reply"] = replyText
	payload["actions_applied"] = appliedSummary
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) hydrateWorkspaceBundle(ctx context.Context, yearRow map[string]any) *TaxYearWorkspaceBundle {
	tid := toInt64(yearRow["id"])
	b := &TaxYearWorkspaceBundle{
		TaxYear:             int(toInt64(yearRow["tax_year"])),
		Status:              toString(yearRow["status"]),
		FilingStatus:        toString(yearRow["filing_status"]),
		DependentsCount:     int(toInt64(yearRow["dependents_count"])),
		TargetFederalRefund: round2(toFloat(yearRow["target_federal_refund"])),
		TargetStateRefund:   round2(toFloat(yearRow["target_state_refund"])),
		NeverOwe:            toBool(yearRow["never_owe"]),
		AboutNarrative:      toString(yearRow["about_narrative"]),
		FederalVerified:     toBool(yearRow["federal_verified"]),
	}
	if raw, err := json.Marshal(yearRow["life_events"]); err == nil {
		_ = json.Unmarshal(raw, &b.LifeEvents)
	}
	if raw, err := json.Marshal(yearRow["home_cards"]); err == nil {
		_ = json.Unmarshal(raw, &b.HomeCards)
	}
	if raw, err := json.Marshal(yearRow["federal_forms"]); err == nil {
		_ = json.Unmarshal(raw, &b.FederalForms)
	}
	if raw, err := json.Marshal(yearRow["w4_recommendations"]); err == nil {
		_ = json.Unmarshal(raw, &b.W4Recommendations)
	}
	b.States, _ = d.loadStatesForTaxYear(ctx, tid)
	b.Documents, _ = d.loadDocumentsForTaxYear(ctx, tid)
	return b
}

func (d *Domain) persistWorkspaceBundle(ctx context.Context, scope HouseholdScope, taxYearID int64, b *TaxYearWorkspaceBundle) error {
	tx, err := d.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	leJSON, _ := json.Marshal(b.LifeEvents)
	hcJSON, _ := json.Marshal(b.HomeCards)
	ffJSON, _ := json.Marshal(b.FederalForms)
	w4JSON, _ := json.Marshal(b.W4Recommendations)

	if _, err := tx.Exec(ctx, `
		UPDATE fin.tax_years
		SET filing_status = $1,
		    dependents_count = $2,
		    target_federal_refund = $3,
		    target_state_refund = $4,
		    never_owe = $5,
		    about_narrative = $6,
		    life_events = $7::jsonb,
		    home_cards = $8::jsonb,
		    federal_forms = $9::jsonb,
		    federal_verified = $10,
		    w4_recommendations = $11::jsonb,
		    updated_at = NOW()
		WHERE id = $12
	`, b.FilingStatus, b.DependentsCount, b.TargetFederalRefund, b.TargetStateRefund,
		b.NeverOwe, b.AboutNarrative, string(leJSON), string(hcJSON), string(ffJSON),
		b.FederalVerified, string(w4JSON), taxYearID); err != nil {
		return err
	}

	// Sync states list
	keepCodes := make([]string, 0, len(b.States))
	for i, st := range b.States {
		sc := strings.ToUpper(strings.TrimSpace(st.StateCode))
		if sc == "" {
			continue
		}
		keepCodes = append(keepCodes, sc)
		fJSON, _ := json.Marshal(st.Forms)
		_, _ = tx.Exec(ctx, `
			INSERT INTO fin.tax_year_states (
				tax_year_id, state_code, state_name, residency_type,
				start_date, end_date, is_estimated_dates, target_refund,
				forms, verified, sort_order
			)
			VALUES ($1, $2, $3, $4, NULLIF($5, '')::date, NULLIF($6, '')::date, $7, $8, $9::jsonb, $10, $11)
			ON CONFLICT (tax_year_id, state_code) DO UPDATE SET
				state_name = EXCLUDED.state_name,
				residency_type = EXCLUDED.residency_type,
				start_date = EXCLUDED.start_date,
				end_date = EXCLUDED.end_date,
				is_estimated_dates = EXCLUDED.is_estimated_dates,
				target_refund = EXCLUDED.target_refund,
				forms = EXCLUDED.forms,
				verified = EXCLUDED.verified,
				sort_order = EXCLUDED.sort_order,
				updated_at = NOW()
		`, taxYearID, sc, st.StateName, st.ResidencyType, st.StartDate, st.EndDate,
			st.IsEstimatedDates, st.TargetRefund, string(fJSON), st.Verified, i)
	}
	if len(keepCodes) == 0 {
		_, _ = tx.Exec(ctx, `DELETE FROM fin.tax_year_states WHERE tax_year_id = $1`, taxYearID)
	} else {
		_, _ = tx.Exec(ctx, `DELETE FROM fin.tax_year_states WHERE tax_year_id = $1 AND NOT (state_code = ANY($2))`, taxYearID, keepCodes)
	}

	// Insert any newly added required documents from AI CPA
	var hhArg any
	if scope.HouseholdID > 0 {
		hhArg = scope.HouseholdID
	}
	for _, doc := range b.Documents {
		if doc.ID > 0 {
			continue
		}
		_, _ = tx.Exec(ctx, `
			INSERT INTO fin.tax_cpa_documents (
				tax_year_id, household_id, doc_type, title, issuer_name,
				scope, state_code, required, status, notes
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'missing', $9)
		`, taxYearID, hhArg, doc.DocType, doc.Title, doc.IssuerName, doc.Scope, doc.StateCode, doc.Required, doc.Notes)
	}

	return tx.Commit(ctx)
}

func (d *Domain) buildTaxCPAContextSnapshot(ctx context.Context, scope HouseholdScope, yearRow map[string]any) map[string]any {
	yr := int(toInt64(yearRow["tax_year"]))
	tid := toInt64(yearRow["id"])

	states, _ := d.loadStatesForTaxYear(ctx, tid)
	docs, _ := d.loadDocumentsForTaxYear(ctx, tid)
	ver := ComputeTaxYearVerification(toBool(yearRow["federal_verified"]), states, docs)

	// Adjacent years (prior + next) for carryover/planning awareness
	pred := d.taxScopePredicate("ty", "$1", "$2")
	otherYears, _ := queryRowsMaps(ctx, d.db, `
		SELECT tax_year, status, filing_status, dependents_count, target_federal_refund, target_state_refund, about_narrative, life_events
		FROM fin.tax_years ty
		WHERE `+pred+` AND ty.tax_year IN ($3, $4)
	`, scope.HouseholdID, scope.UserID, yr-1, yr+1)

	// Live household accounts (strictly visibility-scoped)
	accounts, _ := queryRowsMaps(ctx, d.db, `
		SELECT a.code, a.name, a.account_type, a.current_balance, a.is_asset, COALESCE(i.name, 'Manual') AS institution_name
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = TRUE AND `+accountVisibleSQL("a", "$1", "$2")+`
		ORDER BY a.account_type, a.name
		LIMIT 40
	`, scope.UserID, scope.HouseholdID)

	incomes, _ := queryRowsMaps(ctx, d.db, `
		SELECT name, pay_cadence, gross_per_paycheck, net_per_paycheck, annual_bonus
		FROM fin.income_sources
		WHERE is_active = TRUE
		LIMIT 20
	`)

	// YTD category spending summary (strictly visibility-scoped, no raw merchant leakage!)
	yrStart := time.Date(yr, 1, 1, 0, 0, 0, 0, time.UTC)
	yrEnd := time.Date(yr+1, 1, 1, 0, 0, 0, 0, time.UTC)
	txSummary, _ := queryRowsMaps(ctx, d.db, `
		SELECT COALESCE(c.name, 'Uncategorized') AS category,
		       COALESCE(c.kind, 'expense') AS kind,
		       ROUND(SUM(t.amount), 2) AS net_amount,
		       COUNT(*) AS tx_count
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND `+transactionsVisibleSQL("a", "$3", "$4")+`
		  AND t.is_transfer = FALSE
		  AND t.posted_date >= $1 AND t.posted_date < $2
		GROUP BY 1, 2
		ORDER BY ABS(SUM(t.amount)) DESC
		LIMIT 25
	`, yrStart, yrEnd, scope.UserID, scope.HouseholdID)

	return map[string]any{
		"active_year":          yearRow,
		"states":               states,
		"documents":            docs,
		"verification":         ver,
		"adjacent_tax_years":   otherYears,
		"household_accounts":   accounts,
		"income_sources":       incomes,
		"ytd_category_summary": txSummary,
	}
}

func (d *Domain) handleExportTaxTXF(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	var forms []TaxFormDTO
	if b, mErr := json.Marshal(yearRow["federal_forms"]); mErr == nil {
		_ = json.Unmarshal(b, &forms)
	}
	txf := BuildTaxTXFExport(yr, forms)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="taxes-%d-turbotax.txf"`, yr))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(txf))
}

func (d *Domain) handleExportTaxPacket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	yr, err := parseTaxYearPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	yearRow, err := d.loadTaxYearByNumber(ctx, scope, yr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Tax year not found")
		return
	}
	payload, err := d.buildTaxYearResponse(ctx, scope, yearRow)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	payload["exported_at"] = time.Now().UTC().Format(time.RFC3339)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="taxes-%d-filing-packet.json"`, yr))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(payload)
}
