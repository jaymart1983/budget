package domain

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
)

// ---------------------------------------------------------------------------
// Independent Users + Configurable Households (Invites & Owner Transfer)
// ---------------------------------------------------------------------------

// HouseholdScope represents the authenticated user's current household isolation context.
// Every signed-in user starts as an independent user (HouseholdID == 0) until they create
// a household or accept an email invite into an existing household.
type HouseholdScope struct {
	UserID            string
	UserEmail         string
	HouseholdID       int64
	HouseholdName     string
	IsOwner           bool
	ActiveMemberCount int
}

// CanTransferHouseholdOwner enforces that household ownership can only be transferred
// by the current owner once 2+ (n+1) active members exist in the household.
func CanTransferHouseholdOwner(actorUserID, currentOwnerID string, activeMemberCount int, targetIsActiveMember bool) error {
	if strings.TrimSpace(actorUserID) == "" || strings.TrimSpace(actorUserID) != strings.TrimSpace(currentOwnerID) {
		return errors.New("only the current household owner can transfer ownership")
	}
	if activeMemberCount < 2 {
		return errors.New("at least 2 active household members are required before changing the household owner")
	}
	if !targetIsActiveMember {
		return errors.New("new household owner must be an active member of this household")
	}
	return nil
}

func currentAuthUserEmail(ctx context.Context) string {
	if u, ok := auth.UserFromContext(ctx); ok && u != nil {
		return strings.ToLower(strings.TrimSpace(u.Email))
	}
	return ""
}

// resolveUserHouseholdScope fetches the signed-in user's active household membership (if any).
func (d *Domain) resolveUserHouseholdScope(ctx context.Context) HouseholdScope {
	scope := HouseholdScope{
		UserID:    currentAuthUserID(ctx),
		UserEmail: currentAuthUserEmail(ctx),
	}
	if d.db == nil || scope.UserID == "" {
		return scope
	}

	row, err := queryRowMap(ctx, d.db, `
		SELECT
			h.id AS household_id,
			h.name AS household_name,
			h.owner_user_id,
			(SELECT COUNT(*) FROM fin.household_members hm2 WHERE hm2.household_id = h.id AND hm2.status = 'active') AS active_member_count
		FROM fin.household_members hm
		JOIN fin.households h ON h.id = hm.household_id
		WHERE hm.user_id::text = $1
		  AND hm.status = 'active'
		ORDER BY hm.id ASC
		LIMIT 1
	`, scope.UserID)
	if err != nil {
		return scope
	}
	scope.HouseholdID = toInt64(row["household_id"])
	scope.HouseholdName = toString(row["household_name"])
	scope.IsOwner = strings.TrimSpace(toString(row["owner_user_id"])) == scope.UserID
	scope.ActiveMemberCount = int(toInt64(row["active_member_count"]))
	return scope
}

func (d *Domain) registerHouseholdRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/household", d.authWrap(d.handleGetHousehold))
	mux.Handle("POST /api/household", d.authWrap(d.handleCreateHousehold))
	mux.Handle("PATCH /api/household", d.authWrap(d.handleUpdateHousehold))
	mux.Handle("POST /api/household/invites", d.authWrap(d.handleInviteHouseholdMember))
	mux.Handle("POST /api/household/invites/{id}/accept", d.authWrap(d.handleAcceptHouseholdInvite))
	mux.Handle("POST /api/household/invites/{id}/decline", d.authWrap(d.handleDeclineHouseholdInvite))
	mux.Handle("DELETE /api/household/members/{id}", d.authWrap(d.handleRemoveHouseholdMember))
}

func (d *Domain) handleGetHousehold(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)

	// Always fetch any pending invites addressed to the signed-in user's email
	pendingInvites := make([]map[string]any, 0)
	if scope.UserEmail != "" {
		if rows, err := queryRowsMaps(ctx, d.db, `
			SELECT
				hm.id, hm.household_id, hm.invited_email, hm.role, hm.status, hm.created_at,
				h.name AS household_name,
				COALESCE(inv.display_name, inv.email, 'Household Member') AS invited_by_name,
				COALESCE(inv.email, '') AS invited_by_email
			FROM fin.household_members hm
			JOIN fin.households h ON h.id = hm.household_id
			LEFT JOIN auth.users inv ON inv.id = hm.invited_by_user_id
			WHERE LOWER(hm.invited_email) = LOWER($1)
			  AND hm.status = 'invited'
			ORDER BY hm.created_at DESC
		`, scope.UserEmail); err == nil {
			pendingInvites = rows
		}
	}

	if scope.HouseholdID == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"independent":        true,
			"household":          nil,
			"members":            []map[string]any{},
			"active_member_count": 0,
			"can_transfer_owner": false,
			"pending_invites":    pendingInvites,
		})
		return
	}

	hhRow, err := queryRowMap(ctx, d.db, `
		SELECT h.id, h.name, h.owner_user_id, h.created_at, h.updated_at,
		       COALESCE(u.display_name, u.email, '') AS owner_name,
		       COALESCE(u.email, '') AS owner_email
		FROM fin.households h
		LEFT JOIN auth.users u ON u.id = h.owner_user_id
		WHERE h.id = $1
	`, scope.HouseholdID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	members, err := queryRowsMaps(ctx, d.db, `
		SELECT
			hm.id, hm.household_id, hm.user_id, hm.invited_email, hm.role, hm.status,
			hm.joined_at, hm.created_at,
			COALESCE(u.display_name, '') AS display_name,
			COALESCE(u.email, hm.invited_email) AS email,
			COALESCE(u.avatar_url, '') AS avatar_url
		FROM fin.household_members hm
		LEFT JOIN auth.users u ON u.id = hm.user_id
		WHERE hm.household_id = $1
		  AND hm.status IN ('active', 'invited')
		ORDER BY (CASE WHEN hm.role = 'owner' THEN 0 ELSE 1 END),
		         (CASE WHEN hm.status = 'active' THEN 0 ELSE 1 END),
		         hm.created_at ASC
	`, scope.HouseholdID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	activeCount := 0
	for _, m := range members {
		m["is_self"] = strings.TrimSpace(toString(m["user_id"])) == scope.UserID
		if toString(m["status"]) == "active" {
			activeCount++
		}
	}

	hhRow["is_owner"] = scope.IsOwner
	writeJSON(w, http.StatusOK, map[string]any{
		"independent":         false,
		"household":           hhRow,
		"members":             members,
		"active_member_count": activeCount,
		"can_transfer_owner":  scope.IsOwner && activeCount >= 2,
		"pending_invites":     pendingInvites,
	})
}

func (d *Domain) handleCreateHousehold(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	if scope.UserID == "" {
		writeErr(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	if scope.HouseholdID > 0 {
		writeErr(w, http.StatusConflict, "You are already a member of a household")
		return
	}

	body, err := decodeJSONMap(r)
	if err != nil {
		body = map[string]any{}
	}
	name := strings.TrimSpace(mapString(body, "name", ""))
	if name == "" {
		name = "Household"
	}
	if len(name) > 120 {
		writeErr(w, http.StatusBadRequest, "Household name must be 120 characters or fewer")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	hhRow, err := alTxQueryRowMap(ctx, tx, `
		INSERT INTO fin.households (name, owner_user_id)
		VALUES ($1, $2::uuid)
		RETURNING *
	`, name, scope.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	hhID := toInt64(hhRow["id"])

	if _, err := tx.Exec(ctx, `
		INSERT INTO fin.household_members (
			household_id, user_id, invited_email, role, status, invited_by_user_id, joined_at
		)
		VALUES ($1, $2::uuid, LOWER($3), 'owner', 'active', $2::uuid, NOW())
	`, hhID, scope.UserID, scope.UserEmail); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Link creator's existing independent accounts into the new household
	if _, err := tx.Exec(ctx, `
		UPDATE fin.accounts
		SET household_id = $1, updated_at = NOW()
		WHERE owner_user_id::text = $2 AND household_id IS NULL
	`, hhID, scope.UserID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	hhRow["is_owner"] = true
	writeJSON(w, http.StatusCreated, map[string]any{"household": hhRow})
}

func (d *Domain) handleUpdateHousehold(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	if scope.HouseholdID == 0 {
		writeErr(w, http.StatusNotFound, "You are not currently in a household")
		return
	}
	if !scope.IsOwner {
		writeErr(w, http.StatusForbidden, "Only the household owner can update household settings or transfer ownership")
		return
	}

	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	newName := strings.TrimSpace(mapString(body, "name", ""))
	newOwnerID := strings.TrimSpace(mapString(body, "owner_user_id", ""))
	if newName == "" && newOwnerID == "" {
		writeErr(w, http.StatusBadRequest, "Provide name or owner_user_id to update")
		return
	}
	if len(newName) > 120 {
		writeErr(w, http.StatusBadRequest, "Household name must be 120 characters or fewer")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if newName != "" {
		if _, err := tx.Exec(ctx, `
			UPDATE fin.households SET name = $1, updated_at = NOW() WHERE id = $2
		`, newName, scope.HouseholdID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if newOwnerID != "" && newOwnerID != scope.UserID {
		var targetActive bool
		_ = tx.QueryRow(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM fin.household_members
				WHERE household_id = $1 AND user_id::text = $2 AND status = 'active'
			)
		`, scope.HouseholdID, newOwnerID).Scan(&targetActive)

		if err := CanTransferHouseholdOwner(scope.UserID, scope.UserID, scope.ActiveMemberCount, targetActive); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}

		if _, err := tx.Exec(ctx, `
			UPDATE fin.households SET owner_user_id = $1::uuid, updated_at = NOW() WHERE id = $2
		`, newOwnerID, scope.HouseholdID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if _, err := tx.Exec(ctx, `
			UPDATE fin.household_members
			SET role = CASE WHEN user_id::text = $1 THEN 'owner' ELSE 'member' END,
			    updated_at = NOW()
			WHERE household_id = $2 AND status = 'active'
		`, newOwnerID, scope.HouseholdID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	updated, err := alTxQueryRowMap(ctx, tx, `SELECT * FROM fin.households WHERE id = $1`, scope.HouseholdID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"household": updated})
}

func (d *Domain) handleInviteHouseholdMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	if scope.HouseholdID == 0 {
		writeErr(w, http.StatusBadRequest, "Create a household first before inviting members")
		return
	}

	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	email := strings.ToLower(strings.TrimSpace(mapString(body, "email", "")))
	if email == "" || !strings.Contains(email, "@") || len(email) > 254 {
		writeErr(w, http.StatusBadRequest, "Enter a valid email address")
		return
	}
	if email == scope.UserEmail {
		writeErr(w, http.StatusBadRequest, "You are already a member of this household")
		return
	}

	// Check if already active in this household
	var existingStatus string
	if err := d.db.QueryRow(ctx, `
		SELECT status FROM fin.household_members
		WHERE household_id = $1 AND LOWER(invited_email) = LOWER($2)
	`, scope.HouseholdID, email).Scan(&existingStatus); err == nil && existingStatus == "active" {
		writeErr(w, http.StatusConflict, "That member is already active in this household")
		return
	}

	inviteRow, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.household_members (
			household_id, invited_email, role, status, invited_by_user_id
		)
		VALUES ($1, LOWER($2), 'member', 'invited', NULLIF($3, '')::uuid)
		ON CONFLICT (household_id, LOWER(invited_email))
		DO UPDATE SET
			status = 'invited',
			invited_by_user_id = EXCLUDED.invited_by_user_id,
			updated_at = NOW()
		RETURNING *
	`, scope.HouseholdID, email, scope.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"invite":      inviteRow,
		"in_app_only": true,
	})
}

func (d *Domain) handleAcceptHouseholdInvite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	inviteID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid invite id")
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	if scope.UserID == "" || scope.UserEmail == "" {
		writeErr(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	if scope.HouseholdID > 0 {
		writeErr(w, http.StatusConflict, "Leave your current household before accepting a new household invite")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	inv, err := alTxQueryRowMap(ctx, tx, `
		SELECT * FROM fin.household_members
		WHERE id = $1 AND LOWER(invited_email) = LOWER($2) AND status = 'invited'
	`, inviteID, scope.UserEmail)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Pending household invite not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	hhID := toInt64(inv["household_id"])

	updated, err := alTxQueryRowMap(ctx, tx, `
		UPDATE fin.household_members
		SET user_id = $1::uuid, status = 'active', joined_at = NOW(), updated_at = NOW()
		WHERE id = $2
		RETURNING *
	`, scope.UserID, inviteID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Bring the joining member's independent accounts into the household cleanly
	if _, err := tx.Exec(ctx, `
		UPDATE fin.accounts
		SET household_id = $1, updated_at = NOW()
		WHERE owner_user_id::text = $2 AND household_id IS NULL
	`, hhID, scope.UserID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"membership": updated, "household_id": hhID})
}

func (d *Domain) handleDeclineHouseholdInvite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	inviteID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid invite id")
		return
	}
	email := currentAuthUserEmail(ctx)
	if email == "" {
		writeErr(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	tag, err := d.db.Exec(ctx, `
		UPDATE fin.household_members
		SET status = 'declined', updated_at = NOW()
		WHERE id = $1 AND LOWER(invited_email) = LOWER($2) AND status = 'invited'
	`, inviteID, email)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		writeErr(w, http.StatusNotFound, "Pending household invite not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) handleRemoveHouseholdMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	memberID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid member id")
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	if scope.HouseholdID == 0 {
		writeErr(w, http.StatusNotFound, "You are not currently in a household")
		return
	}

	member, err := queryRowMap(ctx, d.db, `
		SELECT * FROM fin.household_members WHERE id = $1 AND household_id = $2
	`, memberID, scope.HouseholdID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Household member not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	targetUID := strings.TrimSpace(toString(member["user_id"]))
	isSelf := targetUID != "" && targetUID == scope.UserID
	if toString(member["role"]) == "owner" {
		writeErr(w, http.StatusBadRequest, "Transfer household ownership to another active member before removing the owner")
		return
	}
	if !scope.IsOwner && !isSelf {
		writeErr(w, http.StatusForbidden, "Only the household owner can remove other members")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM fin.household_members WHERE id = $1`, memberID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if targetUID != "" {
		// Detach the departed member's accounts back to independent status (zero data loss!)
		if _, err := tx.Exec(ctx, `
			UPDATE fin.accounts SET household_id = NULL, updated_at = NOW()
			WHERE household_id = $1 AND owner_user_id::text = $2
		`, scope.HouseholdID, targetUID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
