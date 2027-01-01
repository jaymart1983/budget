package domain

import "testing"

func TestAccountExplorerVisibilityRedaction(t *testing.T) {
	owner := "00000000-0000-0000-0000-000000000001"
	spouse := "00000000-0000-0000-0000-000000000002"

	// Owner sees raw merchant, description, and raw_payload on obfuscated account
	ownerTx := map[string]any{
		"source":        "plaid",
		"amount":        -64.10,
		"posted_date":   "2026-06-01",
		"merchant_name": "Secret Bakery",
		"description":   "Cake Order #99",
		"category":      "Food",
		"raw_payload":   map[string]any{"name": "SECRET BAKERY #99"},
	}
	if RedactExplorerTransaction(ownerTx, "obfuscated", owner, owner) {
		t.Fatalf("owner must NOT have explorer transaction redacted")
	}
	if ownerTx["merchant_name"] != "Secret Bakery" || ownerTx["obfuscated"] != false {
		t.Fatalf("owner explorer tx unexpectedly modified: %+v", ownerTx)
	}

	// Non-owner on obfuscated account MUST have merchant_name, description, and raw_payload scrubbed
	spouseTx := map[string]any{
		"source":        "simplefin",
		"amount":        -64.10,
		"posted_date":   "2026-06-01",
		"merchant_name": "Secret Bakery",
		"description":   "Cake Order #99",
		"category":      "Food",
		"raw_payload":   map[string]any{"payee": "SECRET BAKERY #99"},
	}
	if !RedactExplorerTransaction(spouseTx, "obfuscated", owner, spouse) {
		t.Fatalf("expected non-owner explorer tx on obfuscated account to be redacted")
	}
	if spouseTx["obfuscated"] != true || spouseTx["merchant_name"] != ObfuscatedPlaceholder || spouseTx["description"] != "" {
		t.Fatalf("leaked merchant/description to non-owner: %+v", spouseTx)
	}
	rp, ok := spouseTx["raw_payload"].(map[string]any)
	if !ok || rp["redacted"] != true || rp["payee"] != nil {
		t.Fatalf("leaked raw_payload to non-owner: %+v", spouseTx["raw_payload"])
	}
	// Amount, posted_date, and category MUST be preserved
	if spouseTx["amount"] != -64.10 || spouseTx["posted_date"] != "2026-06-01" || spouseTx["category"] != "Food" {
		t.Fatalf("expected amount/date/category preserved, got %+v", spouseTx)
	}

	// Snapshot raw_payload scrubbed on balance_only & obfuscated for non-owners while balances preserved
	snap := map[string]any{
		"source":          "plaid",
		"balance_current": 1820.50,
		"raw_payload":     map[string]any{"account_id": "secret-acct"},
	}
	if !RedactExplorerSnapshot(snap, "balance_only", owner, spouse) {
		t.Fatalf("expected snapshot raw_payload redacted for non-owner on balance_only")
	}
	if snap["balance_current"] != 1820.50 {
		t.Fatalf("expected balance_current preserved on redacted snapshot")
	}
	srp, _ := snap["raw_payload"].(map[string]any)
	if srp["redacted"] != true || srp["account_id"] != nil {
		t.Fatalf("leaked snapshot raw_payload: %+v", snap["raw_payload"])
	}
}

func TestUnifiedConnectedSourcesAndAutoMatch(t *testing.T) {
	// Combined single account record with BOTH SimpleFIN and Plaid linked
	acct := map[string]any{
		"external_id":          "sf-acct-123",
		"institution_provider": "simplefin",
		"plaid_item_id":        int64(7),
		"plaid_account_id":     "plaid-acct-xyz",
	}
	isSF, isPlaid, sources := ComputeAccountConnectedSources(acct)
	if !isSF || !isPlaid || len(sources) != 2 || sources[0] != "simplefin" || sources[1] != "plaid" {
		t.Fatalf("expected both simplefin & plaid connected sources, got sf=%v plaid=%v sources=%v", isSF, isPlaid, sources)
	}

	// Auto-match Plaid account to existing SimpleFIN account by institution/mask/name
	existing := []map[string]any{
		{
			"id":               int64(10),
			"name":             "Everyday Checking",
			"institution_name": "First Platypus Bank",
			"account_type":     "checking",
			"last_four":        "4411",
			"plaid_account_id": "",
		},
		{
			"id":               int64(11),
			"name":             "Travel Rewards Visa",
			"institution_name": "Second Horizon Credit",
			"account_type":     "credit_card",
			"last_four":        "8899",
			"plaid_account_id": "",
		},
	}
	// Exact mask match
	if got := SuggestMatchingSimpleFINAccount("First Platypus Bank", "Checking", "4411", "checking", existing); got != 10 {
		t.Fatalf("expected mask match to account 10, got %d", got)
	}
	// Institution + type + name fuzzy match even without mask
	if got := SuggestMatchingSimpleFINAccount("Second Horizon Credit", "Travel Rewards", "", "credit_card", existing); got != 11 {
		t.Fatalf("expected fuzzy match to account 11, got %d", got)
	}
}
