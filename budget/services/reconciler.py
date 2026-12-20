"""Categorization, transfer pairing, recurring bill matching, bill-creep alerts, and receipt matching."""

from __future__ import annotations

import json
import re
from datetime import date, timedelta
from decimal import Decimal
from difflib import SequenceMatcher
from typing import Any

from budget.services.calculators import q2, to_decimal

_REGEX_HINT_RE = re.compile(r"[|^$*+?\[\]()]|\\[dwsb]")

# Ordered smart fallback heuristics: (category_name, mark_transfer, positive_only, keywords)
_FALLBACK_HEURISTICS: tuple[tuple[str, bool, bool, tuple[str, ...]], ...] = (
    (
        "Credit Card Payment / Transfer",
        True,
        False,
        (
            "payment thank you",
            "autopay payment",
            "credit card payment",
            "credit crd",
            "chase credit crd",
            "capital one mobile pmt",
            "capital one online pmt",
            "wf credit card auto pay",
            "online banking transfer",
            "transfer to ",
            "transfer from ",
            "autopay transfer",
            "citi autopay",
        ),
    ),
    (
        "Vehicle Fuel & Gas",
        False,
        False,
        (
            "costco gas",
            "shell oil",
            "chevron",
            "exxon",
            "mobil",
            "maverik",
            "sinclair",
            "arco ",
            "valero",
            "circle k",
            "pilot travel",
            "love's",
            "gas station",
            "fuel center",
        ),
    ),
    (
        "Mortgage & Housing",
        False,
        False,
        (
            "pennymac",
            "mortgage",
            "mr. cooper",
            "rocket mortgage",
            "homeowners assoc",
            "hoa dues",
            "property tax",
        ),
    ),
    (
        "Internet & Mobile",
        False,
        False,
        (
            "sparklight",
            "t-mobile",
            "tmobile",
            "us mobile",
            "verizon wireless",
            "at&t",
            "comcast",
            "xfinity",
            "starlink",
            "google fi",
        ),
    ),
    (
        "Utilities (Electric/Gas/Water/Trash)",
        False,
        False,
        (
            "idaho power",
            "intermountain gas",
            "duke energy",
            "electric",
            "natural gas",
            "water utility",
            "city water",
            "sewer",
            "waste management",
            "republic services",
            "trash service",
            "power company",
        ),
    ),
    (
        "Student Loans & Debt",
        False,
        False,
        (
            "sofi",
            "aidvantage",
            "mohela",
            "nelnet",
            "navient",
            "dept of ed",
            "student loan",
        ),
    ),
    (
        "Food & Groceries",
        False,
        False,
        (
            "costco",
            "walmart",
            "kroger",
            "albertsons",
            "safeway",
            "winco",
            "trader joe",
            "whole foods",
            "aldi",
            "publix",
            "sprouts",
            "fred meyer",
            "smiths food",
            "meijer",
            "grocery",
            "supermarket",
        ),
    ),
    (
        "Dining & Going Out",
        False,
        False,
        (
            "starbucks",
            "mcdonald",
            "chick-fil-a",
            "chipotle",
            "panera",
            "wendy's",
            "taco bell",
            "subway",
            "doordash",
            "uber eats",
            "grubhub",
            "pizza",
            "coffee",
            "cafe",
            "restaurant",
            "brewery",
            "bakery",
        ),
    ),
    (
        "Subscriptions & Streaming",
        False,
        False,
        (
            "netflix",
            "spotify",
            "hulu",
            "disney+",
            "disney plus",
            "youtube",
            "apple.com/bill",
            "amazon prime",
            "audible",
            "icloud",
            "google one",
            "openai",
            "chatgpt",
            "claude.ai",
            "anthropic",
            "peacock",
            "paramount+",
            "max.com",
        ),
    ),
    (
        "Health, Fitness & Insurance",
        False,
        False,
        (
            "cvs/pharmacy",
            "walgreens",
            "pharmacy",
            "dental",
            "clinic",
            "hospital",
            "ymca",
            "fitness",
            "geico",
            "state farm",
            "progressive",
            "allstate",
            "usaa",
            "insurance",
            "blue cross",
            "cigna",
            "aetna",
        ),
    ),
    (
        "Auto Payment & Maintenance",
        False,
        False,
        (
            "auto loan",
            "toyota financial",
            "honda financial",
            "ally auto",
            "ford credit",
            "jiffy lube",
            "discount tire",
            "les schwab",
            "autozone",
            "o'reilly auto",
            "car wash",
            "dmv",
        ),
    ),
    (
        "Childcare & Family",
        False,
        False,
        (
            "daycare",
            "preschool",
            "childcare",
            "pediatric",
            "tuition",
        ),
    ),
    (
        "529 & Investing",
        False,
        False,
        (
            "529 plan",
            "fidelity",
            "vanguard",
            "schwab",
            "wealthfront",
            "betterment",
        ),
    ),
    (
        "Paycheck / Salary",
        False,
        True,
        (
            "payroll",
            "direct dep",
            "salary",
            "paycheck",
            "adp ",
            "workday",
            "gusto",
        ),
    ),
    (
        "Shopping & Household",
        False,
        False,
        (
            "amazon",
            "amzn",
            "target",
            "home depot",
            "lowe's",
            "lowes",
            "ikea",
            "best buy",
            "etsy",
        ),
    ),
    (
        "Travel & Recreation",
        False,
        False,
        (
            "delta air",
            "united air",
            "southwest air",
            "american air",
            "airbnb",
            "marriott",
            "hilton",
            "hyatt",
            "hotel",
            "expedia",
        ),
    ),
)


def _pattern_matches(pattern: str, text: str) -> bool:
    pat = (pattern or "").strip()
    if not pat or not text:
        return False
    explicit_regex = False
    if pat.lower().startswith("regex:"):
        pat = pat[6:].strip()
        explicit_regex = True
    elif pat.lower().startswith("re:"):
        pat = pat[3:].strip()
        explicit_regex = True

    if explicit_regex or _REGEX_HINT_RE.search(pat):
        try:
            return re.search(pat, text, re.IGNORECASE) is not None
        except re.error:
            return pat.lower() in text.lower()
    return pat.lower() in text.lower()


def _normalize_merchant(name: str) -> str:
    cleaned = (name or "").lower()
    # Strip store numbers like #1234, *1234, trailing numeric ids
    cleaned = re.sub(r"[#*]\s*\d+", " ", cleaned)
    cleaned = re.sub(r"\b(inc|llc|corp|co|store|pos|debit|purchase|card|ach|web|pmt)\b", " ", cleaned)
    cleaned = re.sub(r"[^a-z0-9\s]+", " ", cleaned)
    return re.sub(r"\s+", " ", cleaned).strip()


def _merchant_similarity(a: str, b: str) -> float:
    na = _normalize_merchant(a)
    nb = _normalize_merchant(b)
    if not na or not nb:
        return 0.0
    if na == nb:
        return 1.0
    if na in nb or nb in na:
        shorter = min(len(na), len(nb))
        if shorter >= 4:
            return 0.90
    tokens_a = {t for t in na.split() if len(t) >= 2}
    tokens_b = {t for t in nb.split() if len(t) >= 2}
    token_score = 0.0
    if tokens_a and tokens_b:
        overlap = len(tokens_a & tokens_b)
        token_score = overlap / min(len(tokens_a), len(tokens_b))
    seq_score = SequenceMatcher(None, na, nb).ratio()
    return max(seq_score, token_score * 0.92)


async def apply_categorization_rules(
    conn: Any,
    transaction_ids: list[int] | None = None,
) -> int:
    """Apply active ``fin.categorization_rules`` (priority ASC) plus built-in fallback heuristics."""
    if transaction_ids is not None and len(transaction_ids) == 0:
        return 0

    updated = 0
    async with conn.cursor() as cur:
        await cur.execute("SELECT id, name FROM fin.categories WHERE is_active = TRUE")
        cat_rows = await cur.fetchall()
        cat_by_name = {row["name"]: int(row["id"]) for row in cat_rows}
        uncat_id = cat_by_name.get("Uncategorized")

        await cur.execute(
            """
            SELECT id, name, match_pattern, match_field, category_id, set_merchant_name, mark_transfer
            FROM fin.categorization_rules
            WHERE is_active = TRUE
            ORDER BY priority ASC, id ASC
            """
        )
        rules = await cur.fetchall()

        if transaction_ids is not None:
            await cur.execute(
                """
                SELECT id, amount, merchant_name, description, category_id, is_transfer
                FROM fin.transactions
                WHERE id = ANY(%s)
                """,
                (transaction_ids,),
            )
        else:
            await cur.execute(
                """
                SELECT id, amount, merchant_name, description, category_id, is_transfer
                FROM fin.transactions
                WHERE category_id IS NULL OR category_id = %s
                """,
                (uncat_id,),
            )
        txs = await cur.fetchall()

        for tx in txs:
            merchant = str(tx["merchant_name"] or "")
            desc = str(tx["description"] or "")
            combined = f"{merchant} {desc}".strip()
            amount = to_decimal(tx["amount"])

            matched_category_id: int | None = None
            new_merchant: str | None = None
            mark_transfer = bool(tx["is_transfer"])

            # 1. User-defined rules in priority order
            for rule in rules:
                field = rule["match_field"]
                if field == "merchant":
                    haystack = merchant
                elif field == "description":
                    haystack = desc
                else:
                    haystack = combined

                if _pattern_matches(rule["match_pattern"], haystack):
                    matched_category_id = int(rule["category_id"])
                    if rule["set_merchant_name"]:
                        new_merchant = str(rule["set_merchant_name"]).strip()
                    if rule["mark_transfer"]:
                        mark_transfer = True
                    break

            # 2. Built-in household heuristics fallback
            if matched_category_id is None:
                low_combined = combined.lower()
                for cat_name, is_xfer, pos_only, keywords in _FALLBACK_HEURISTICS:
                    if pos_only and amount <= Decimal("0"):
                        continue
                    if any(kw in low_combined for kw in keywords):
                        cid = cat_by_name.get(cat_name)
                        if cid is not None:
                            matched_category_id = cid
                            if is_xfer:
                                mark_transfer = True
                            break

            if matched_category_id is None:
                continue

            changed = (
                matched_category_id != tx["category_id"]
                or (new_merchant is not None and new_merchant != merchant)
                or mark_transfer != bool(tx["is_transfer"])
            )
            if not changed:
                continue

            await cur.execute(
                """
                UPDATE fin.transactions
                SET category_id = %s,
                    merchant_name = COALESCE(%s, merchant_name),
                    is_transfer = %s,
                    updated_at = NOW()
                WHERE id = %s
                """,
                (matched_category_id, new_merchant, mark_transfer, int(tx["id"])),
            )
            updated += 1

    await conn.commit()
    return updated


async def detect_and_pair_transfers(conn: Any, days_window: int = 4) -> int:
    """Pair opposite-sign equal-amount transactions across different accounts within ``days_window`` days.

    Returns the number of transfer pairs linked.
    """
    window = max(0, int(days_window))
    pairs_linked = 0

    async with conn.cursor() as cur:
        await cur.execute(
            "SELECT id FROM fin.categories WHERE name = 'Credit Card Payment / Transfer' LIMIT 1"
        )
        xfer_cat_row = await cur.fetchone()
        xfer_cat_id = int(xfer_cat_row["id"]) if xfer_cat_row else None

        await cur.execute("SELECT id FROM fin.categories WHERE name = 'Uncategorized' LIMIT 1")
        uncat_row = await cur.fetchone()
        uncat_id = int(uncat_row["id"]) if uncat_row else None

        await cur.execute(
            """
            SELECT t.id, t.account_id, t.posted_date, t.amount, t.merchant_name,
                   t.description, t.category_id, a.account_type
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            WHERE a.is_active = TRUE
              AND t.transfer_pair_id IS NULL
              AND t.amount <> 0
            ORDER BY t.posted_date ASC, t.id ASC
            """
        )
        candidates = await cur.fetchall()

        # Partition by absolute amount for O(n) average matching
        negatives_by_amt: dict[Decimal, list[dict[str, Any]]] = {}
        positives_by_amt: dict[Decimal, list[dict[str, Any]]] = {}
        for row in candidates:
            amt = q2(to_decimal(row["amount"]))
            if amt < Decimal("0"):
                negatives_by_amt.setdefault(abs(amt), []).append(row)
            elif amt > Decimal("0"):
                positives_by_amt.setdefault(amt, []).append(row)

        paired_ids: set[int] = set()
        xfer_keywords = ("payment", "autopay", "transfer", "thank you", "credit crd", "pmt", "ach")

        for abs_amt, negs in negatives_by_amt.items():
            pos_list = positives_by_amt.get(abs_amt)
            if not pos_list:
                continue

            for neg in negs:
                neg_id = int(neg["id"])
                if neg_id in paired_ids:
                    continue

                best_pos: dict[str, Any] | None = None
                best_rank: tuple[int, int] | None = None

                for pos in pos_list:
                    pos_id = int(pos["id"])
                    if pos_id in paired_ids:
                        continue
                    if int(pos["account_id"]) == int(neg["account_id"]):
                        continue
                    day_diff = abs((pos["posted_date"] - neg["posted_date"]).days)
                    if day_diff > window:
                        continue

                    text = (
                        f"{neg['merchant_name']} {neg['description']} "
                        f"{pos['merchant_name']} {pos['description']}"
                    ).lower()
                    has_hint = 0 if any(kw in text for kw in xfer_keywords) else 1
                    rank = (has_hint, day_diff)
                    if best_rank is None or rank < best_rank:
                        best_rank = rank
                        best_pos = pos

                if best_pos is None:
                    continue

                pos_id = int(best_pos["id"])
                paired_ids.add(neg_id)
                paired_ids.add(pos_id)

                for tx_id, partner_id, row in (
                    (neg_id, pos_id, neg),
                    (pos_id, neg_id, best_pos),
                ):
                    new_cat = row["category_id"]
                    if xfer_cat_id is not None and (new_cat is None or new_cat == uncat_id):
                        new_cat = xfer_cat_id
                    await cur.execute(
                        """
                        UPDATE fin.transactions
                        SET is_transfer = TRUE,
                            transfer_pair_id = %s,
                            category_id = %s,
                            updated_at = NOW()
                        WHERE id = %s
                        """,
                        (partner_id, new_cat, tx_id),
                    )
                pairs_linked += 1

    await conn.commit()
    return pairs_linked


def _next_month_first(month_start: date) -> date:
    if month_start.month == 12:
        return date(month_start.year + 1, 1, 1)
    return date(month_start.year, month_start.month + 1, 1)


async def auto_match_recurring_bills(conn: Any, budget_month: date) -> dict[str, Any]:
    """Ensure monthly bill occurrences, auto-match transactions, track price drift, and sync monthly sheets."""
    month_start = date(budget_month.year, budget_month.month, 1)
    month_end = _next_month_first(month_start)
    window_start = month_start - timedelta(days=3)
    window_end = month_end + timedelta(days=3)

    occurrences_ensured = 0
    matched_bills: list[dict[str, Any]] = []
    bill_creep_alerts = 0
    price_drift_updates = 0

    async with conn.cursor() as cur:
        # Check if a V2 monthly budget sheet exists for this month
        await cur.execute(
            "SELECT id FROM fin.monthly_budgets WHERE budget_month = %s LIMIT 1",
            (month_start,),
        )
        mb_row = await cur.fetchone()
        monthly_budget_id = int(mb_row["id"]) if mb_row else None

        # 1. Ensure occurrence rows exist for all active monthly bills (excluding variable buckets)
        await cur.execute(
            """
            SELECT id, name, expected_amount, due_day, account_id, match_pattern, is_variable
            FROM fin.recurring_bills
            WHERE is_active = TRUE
              AND cadence = 'monthly'
              AND item_kind = 'bill'
            ORDER BY sort_order ASC, id ASC
            """
        )
        active_bills = await cur.fetchall()

        for bill in active_bills:
            await cur.execute(
                """
                INSERT INTO fin.recurring_bill_occurrences (
                    recurring_bill_id, budget_month, expected_amount
                )
                VALUES (%s, %s, %s)
                ON CONFLICT (recurring_bill_id, budget_month) DO NOTHING
                """,
                (int(bill["id"]), month_start, bill["expected_amount"]),
            )
            occurrences_ensured += 1

        # 2. Load unmatched bill occurrences (plus all grouped multi-charge bills) for this month
        await cur.execute(
            """
            SELECT o.id AS occ_id, o.recurring_bill_id, o.expected_amount,
                   o.matched_transaction_id AS occ_matched_tx_id,
                   o.is_paid AS occ_is_paid,
                   b.expected_amount AS bill_expected_amount,
                   b.name, b.due_day, b.account_id, b.match_pattern, b.is_variable,
                   COALESCE(b.group_all_matches, FALSE) AS group_all_matches
            FROM fin.recurring_bill_occurrences o
            JOIN fin.recurring_bills b ON b.id = o.recurring_bill_id
            WHERE o.budget_month = %s
              AND (
                  (o.matched_transaction_id IS NULL AND o.is_paid = FALSE)
                  OR COALESCE(b.group_all_matches, FALSE) = TRUE
              )
              AND b.is_active = TRUE
              AND b.item_kind = 'bill'
            ORDER BY b.sort_order ASC, b.id ASC
            """,
            (month_start,),
        )
        unmatched_occs = await cur.fetchall()

        # 3. Load candidate unlinked outgoing cashflow non-reimbursement transactions in window
        await cur.execute(
            """
            SELECT t.id, t.account_id, t.posted_date, t.amount, t.merchant_name,
                   t.description, t.is_transfer
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            LEFT JOIN fin.categories c ON c.id = t.category_id
            WHERE a.is_active = TRUE
              AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
              AND t.posted_date >= %s
              AND t.posted_date < %s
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
            """,
            (window_start, window_end),
        )
        tx_candidates = await cur.fetchall()
        used_tx_ids: set[int] = set()

        for occ in unmatched_occs:
            bill_id = int(occ["recurring_bill_id"])
            bill_name = str(occ["name"])
            expected = abs(q2(to_decimal(occ["expected_amount"])))
            bill_expected = abs(q2(to_decimal(occ["bill_expected_amount"])))
            is_variable = bool(occ["is_variable"])
            group_all = bool(occ["group_all_matches"])
            match_pattern = str(occ["match_pattern"] or "").strip()
            bill_account_id = occ["account_id"]

            if group_all:
                grouped_txs: list[dict[str, Any]] = []
                for tx in tx_candidates:
                    tx_id = int(tx["id"])
                    if tx_id in used_tx_ids:
                        continue
                    if not (month_start <= tx["posted_date"] < month_end):
                        continue
                    if bool(tx["is_transfer"]) and not match_pattern:
                        continue

                    tx_text = f"{tx['merchant_name']} {tx['description']}".strip()
                    if match_pattern:
                        if not _pattern_matches(match_pattern, tx_text):
                            continue
                    else:
                        name_score = max(
                            _merchant_similarity(bill_name, str(tx["merchant_name"] or "")),
                            _merchant_similarity(bill_name, tx_text),
                        )
                        if name_score < 0.75:
                            continue
                    grouped_txs.append(tx)

                if not grouped_txs:
                    continue

                for tx in grouped_txs:
                    used_tx_ids.add(int(tx["id"]))

                line_id: int | None = None
                if monthly_budget_id is not None:
                    await cur.execute(
                        """
                        SELECT id, matched_transaction_id
                        FROM fin.monthly_budget_lines
                        WHERE monthly_budget_id = %s
                          AND recurring_bill_id = %s
                        LIMIT 1
                        """,
                        (monthly_budget_id, bill_id),
                    )
                    line_row = await cur.fetchone()
                    if line_row:
                        line_id = int(line_row["id"])
                        if line_row["matched_transaction_id"] is not None:
                            await cur.execute(
                                """
                                INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
                                VALUES (%s, %s)
                                ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
                                """,
                                (line_id, int(line_row["matched_transaction_id"])),
                            )

                if line_id is not None:
                    if occ["occ_matched_tx_id"] is not None:
                        await cur.execute(
                            """
                            INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
                            VALUES (%s, %s)
                            ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
                            """,
                            (line_id, int(occ["occ_matched_tx_id"])),
                        )
                    for tx in grouped_txs:
                        await cur.execute(
                            """
                            INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
                            VALUES (%s, %s)
                            ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
                            """,
                            (line_id, int(tx["id"])),
                        )
                    await cur.execute(
                        """
                        SELECT t.id, t.posted_date, t.amount
                        FROM fin.monthly_line_transactions mlt
                        JOIN fin.transactions t ON t.id = mlt.transaction_id
                        WHERE mlt.monthly_budget_line_id = %s
                        ORDER BY t.posted_date DESC, t.id DESC
                        """,
                        (line_id,),
                    )
                    all_linked = await cur.fetchall()
                else:
                    all_linked = list(grouped_txs)
                    if occ["occ_matched_tx_id"] is not None:
                        existing_ids = {int(t["id"]) for t in all_linked}
                        if int(occ["occ_matched_tx_id"]) not in existing_ids:
                            await cur.execute(
                                "SELECT id, posted_date, amount FROM fin.transactions WHERE id = %s",
                                (int(occ["occ_matched_tx_id"]),),
                            )
                            prev_tx = await cur.fetchone()
                            if prev_tx:
                                all_linked.append(prev_tx)
                    all_linked.sort(key=lambda t: (t["posted_date"], int(t["id"])), reverse=True)

                actual = q2(sum((abs(to_decimal(t["amount"])) for t in all_linked), Decimal("0")))
                paid_date = max(t["posted_date"] for t in all_linked)
                tx_id = int(all_linked[0]["id"])
                linked_tx_ids = [int(t["id"]) for t in all_linked]

                await cur.execute(
                    """
                    UPDATE fin.recurring_bill_occurrences
                    SET is_paid = TRUE,
                        actual_amount = %s,
                        paid_date = %s,
                        matched_transaction_id = %s,
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (actual, paid_date, tx_id, int(occ["occ_id"])),
                )

                # Grouped multi-charge bills record summed monthly actual without overwriting expected_amount
                await cur.execute(
                    """
                    UPDATE fin.recurring_bills
                    SET last_seen_tx_id = %s,
                        last_seen_at = NOW(),
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (tx_id, bill_id),
                )

                if line_id is not None:
                    await cur.execute(
                        """
                        UPDATE fin.monthly_budget_lines
                        SET is_paid = TRUE,
                            actual_amount = %s,
                            paid_date = %s,
                            matched_transaction_id = %s,
                            updated_at = NOW()
                        WHERE id = %s
                        """,
                        (actual, paid_date, tx_id, line_id),
                    )

                creep_detected = False
                if expected > Decimal("0") and actual > expected:
                    delta = q2(actual - expected)
                    pct_inc = delta / expected
                    if pct_inc > Decimal("0.05") and delta > Decimal("3.00"):
                        creep_detected = True
                        await cur.execute(
                            """
                            SELECT id FROM ops.ai_insights
                            WHERE kind = 'bill_creep'
                              AND metadata->>'recurring_bill_id' = %s
                              AND metadata->>'budget_month' = %s
                            LIMIT 1
                            """,
                            (str(bill_id), month_start.isoformat()),
                        )
                        existing_alert = await cur.fetchone()
                        if not existing_alert:
                            severity = "alert" if pct_inc >= Decimal("0.15") else "warning"
                            pct_disp = round(float(pct_inc) * 100, 1)
                            title = f"Bill creep detected: {bill_name} (+${delta:.2f})"
                            body = (
                                f"{bill_name} billed ${actual:.2f} across {len(linked_tx_ids)} charges through "
                                f"{paid_date.isoformat()}, which is ${delta:.2f} (+{pct_disp}%) above the "
                                f"expected ${expected:.2f} for {month_start.strftime('%B %Y')}."
                            )
                            meta = {
                                "recurring_bill_id": bill_id,
                                "budget_month": month_start.isoformat(),
                                "matched_transaction_id": tx_id,
                                "matched_transaction_ids": linked_tx_ids,
                                "expected_amount": f"{expected:.2f}",
                                "actual_amount": f"{actual:.2f}",
                                "delta": f"{delta:.2f}",
                                "pct_increase": pct_disp,
                            }
                            await cur.execute(
                                """
                                INSERT INTO ops.ai_insights (
                                    kind, severity, title, body, estimated_monthly_savings, source, metadata
                                )
                                VALUES ('bill_creep', %s, %s, %s, %s, 'reconciler', %s::jsonb)
                                """,
                                (severity, title, body, delta, json.dumps(meta)),
                            )
                            bill_creep_alerts += 1

                matched_bills.append(
                    {
                        "recurring_bill_id": bill_id,
                        "bill_name": bill_name,
                        "transaction_id": tx_id,
                        "transaction_ids": linked_tx_ids,
                        "linked_count": len(linked_tx_ids),
                        "grouped": True,
                        "expected_amount": expected,
                        "actual_amount": actual,
                        "paid_date": paid_date.isoformat(),
                        "bill_creep": creep_detected,
                        "price_changed": False,
                    }
                )
                continue

            best_tx: dict[str, Any] | None = None
            best_score = 0.0

            for tx in tx_candidates:
                tx_id = int(tx["id"])
                if tx_id in used_tx_ids:
                    continue
                if bool(tx["is_transfer"]) and not match_pattern:
                    continue

                tx_text = f"{tx['merchant_name']} {tx['description']}".strip()
                explicit_pattern_hit = False
                if match_pattern:
                    if not _pattern_matches(match_pattern, tx_text):
                        continue
                    explicit_pattern_hit = True
                    name_score = 0.95
                else:
                    name_score = max(
                        _merchant_similarity(bill_name, str(tx["merchant_name"] or "")),
                        _merchant_similarity(bill_name, tx_text),
                    )
                    if name_score < 0.55:
                        continue

                actual = abs(q2(to_decimal(tx["amount"])))
                if expected > Decimal("0"):
                    pct_diff = abs(actual - expected) / expected
                    if is_variable:
                        if pct_diff > Decimal("0.25"):
                            continue
                    else:
                        # Fixed bills allow +/-5%, or up to +25% upward creep on strong pattern/name match
                        allow_creep = (explicit_pattern_hit or name_score >= 0.80) and actual > expected
                        max_tol = Decimal("0.25") if allow_creep else Decimal("0.05")
                        if pct_diff > max_tol:
                            continue
                    amt_score = max(0.0, 1.0 - float(pct_diff))
                else:
                    amt_score = 0.5

                acct_matches = bill_account_id is not None and tx["account_id"] == bill_account_id
                acct_bonus = 0.15 if acct_matches else 0.0
                score = (0.55 * name_score) + (0.30 * amt_score) + acct_bonus
                if score > best_score:
                    best_score = score
                    best_tx = tx

            if best_tx is None:
                continue

            tx_id = int(best_tx["id"])
            used_tx_ids.add(tx_id)
            actual = abs(q2(to_decimal(best_tx["amount"])))
            paid_date = best_tx["posted_date"]

            await cur.execute(
                """
                UPDATE fin.recurring_bill_occurrences
                SET is_paid = TRUE,
                    actual_amount = %s,
                    paid_date = %s,
                    matched_transaction_id = %s,
                    updated_at = NOW()
                WHERE id = %s
                """,
                (actual, paid_date, tx_id, int(occ["occ_id"])),
            )

            price_drifted = (not is_variable) and (abs(actual - bill_expected) >= Decimal("0.01"))
            if price_drifted:
                await cur.execute(
                    """
                    UPDATE fin.recurring_bills
                    SET previous_expected_amount = expected_amount,
                        expected_amount = %s,
                        price_review_status = 'needs_review',
                        price_changed_at = NOW(),
                        last_seen_tx_id = %s,
                        last_seen_at = NOW(),
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (actual, tx_id, bill_id),
                )
                price_drift_updates += 1
            else:
                await cur.execute(
                    """
                    UPDATE fin.recurring_bills
                    SET last_seen_tx_id = %s,
                        last_seen_at = NOW(),
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (tx_id, bill_id),
                )

            if monthly_budget_id is not None:
                await cur.execute(
                    """
                    UPDATE fin.monthly_budget_lines
                    SET is_paid = TRUE,
                        actual_amount = %s,
                        paid_date = %s,
                        matched_transaction_id = %s,
                        price_changed = CASE WHEN %s THEN TRUE ELSE price_changed END,
                        previous_amount = CASE
                            WHEN %s THEN COALESCE(previous_amount, expected_amount)
                            ELSE previous_amount
                        END,
                        updated_at = NOW()
                    WHERE monthly_budget_id = %s
                      AND recurring_bill_id = %s
                    RETURNING id
                    """,
                    (
                        actual,
                        paid_date,
                        tx_id,
                        price_drifted,
                        price_drifted,
                        monthly_budget_id,
                        bill_id,
                    ),
                )
                upd_line = await cur.fetchone()
                if upd_line:
                    await cur.execute(
                        """
                        INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
                        VALUES (%s, %s)
                        ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
                        """,
                        (int(upd_line["id"]), tx_id),
                    )

            creep_detected = False
            if expected > Decimal("0") and actual > expected:
                delta = q2(actual - expected)
                pct_inc = delta / expected
                if pct_inc > Decimal("0.05") and delta > Decimal("3.00"):
                    creep_detected = True
                    await cur.execute(
                        """
                        SELECT id FROM ops.ai_insights
                        WHERE kind = 'bill_creep'
                          AND metadata->>'recurring_bill_id' = %s
                          AND metadata->>'budget_month' = %s
                        LIMIT 1
                        """,
                        (str(bill_id), month_start.isoformat()),
                    )
                    existing_alert = await cur.fetchone()
                    if not existing_alert:
                        severity = "alert" if pct_inc >= Decimal("0.15") else "warning"
                        pct_disp = round(float(pct_inc) * 100, 1)
                        title = f"Bill creep detected: {bill_name} (+${delta:.2f})"
                        body = (
                            f"{bill_name} billed ${actual:.2f} on {paid_date.isoformat()}, which is "
                            f"${delta:.2f} (+{pct_disp}%) above the expected ${expected:.2f} for "
                            f"{month_start.strftime('%B %Y')}. Review the latest statement for rate hikes "
                            f"or added fees."
                        )
                        meta = {
                            "recurring_bill_id": bill_id,
                            "budget_month": month_start.isoformat(),
                            "matched_transaction_id": tx_id,
                            "expected_amount": f"{expected:.2f}",
                            "actual_amount": f"{actual:.2f}",
                            "delta": f"{delta:.2f}",
                            "pct_increase": pct_disp,
                        }
                        await cur.execute(
                            """
                            INSERT INTO ops.ai_insights (
                                kind, severity, title, body, estimated_monthly_savings, source, metadata
                            )
                            VALUES ('bill_creep', %s, %s, %s, %s, 'reconciler', %s::jsonb)
                            """,
                            (severity, title, body, delta, json.dumps(meta)),
                        )
                        bill_creep_alerts += 1

            matched_bills.append(
                {
                    "recurring_bill_id": bill_id,
                    "bill_name": bill_name,
                    "transaction_id": tx_id,
                    "expected_amount": expected,
                    "actual_amount": actual,
                    "paid_date": paid_date.isoformat(),
                    "bill_creep": creep_detected,
                    "price_changed": price_drifted,
                }
            )

    await conn.commit()
    return {
        "budget_month": month_start.isoformat(),
        "occurrences_ensured": occurrences_ensured,
        "matched_count": len(matched_bills),
        "bill_creep_alerts": bill_creep_alerts,
        "price_drift_updates": price_drift_updates,
        "matched_bills": matched_bills,
    }


async def match_receipt_to_transaction(
    conn: Any,
    receipt_id: int,
) -> tuple[int | None, float]:
    """Fuzzy-match a receipt in ``fin.receipts`` to an unlinked ``fin.transactions`` row (±4 days)."""
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT id, merchant_name, receipt_date, total, tip, matched_transaction_id
            FROM fin.receipts
            WHERE id = %s
            LIMIT 1
            """,
            (receipt_id,),
        )
        receipt = await cur.fetchone()
        if not receipt:
            return (None, 0.0)

        rcpt_date: date = receipt["receipt_date"]
        rcpt_total = abs(q2(to_decimal(receipt["total"])))
        rcpt_merchant = str(receipt["merchant_name"] or "")
        start_d = rcpt_date - timedelta(days=4)
        end_d = rcpt_date + timedelta(days=4)

        await cur.execute(
            """
            SELECT t.id, t.posted_date, t.transacted_date, t.amount, t.merchant_name,
                   t.description, COALESCE(c.name, '') AS category_name
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            LEFT JOIN fin.categories c ON c.id = t.category_id
            WHERE a.is_active = TRUE
              AND (t.posted_date BETWEEN %s AND %s OR t.transacted_date BETWEEN %s AND %s)
              AND t.amount < 0
              AND t.is_transfer = FALSE
              AND NOT EXISTS (
                  SELECT 1 FROM fin.receipts r
                  WHERE r.matched_transaction_id = t.id AND r.id <> %s
              )
            ORDER BY t.posted_date ASC, t.id ASC
            """,
            (start_d, end_d, start_d, end_d, receipt_id),
        )
        candidates = await cur.fetchall()

        best_tx_id: int | None = None
        best_conf = 0.0

        for tx in candidates:
            tx_amt = abs(q2(to_decimal(tx["amount"])))
            amt_diff = abs(tx_amt - rcpt_total)
            used_tip_tolerance = False

            if amt_diff <= Decimal("0.05"):
                amt_score = 1.0 - float(amt_diff)
            elif (
                rcpt_total > Decimal("0")
                and tx_amt > rcpt_total
                and (tx_amt - rcpt_total) / rcpt_total <= Decimal("0.25")
            ):
                # Tip added after receipt subtotal/total printed (restaurants / dining)
                used_tip_tolerance = True
                tip_pct = float((tx_amt - rcpt_total) / rcpt_total)
                is_dining = "dining" in str(tx["category_name"]).lower()
                amt_score = (0.84 if is_dining else 0.76) - (tip_pct * 0.20)
            else:
                continue

            merchant_score = max(
                _merchant_similarity(rcpt_merchant, str(tx["merchant_name"] or "")),
                _merchant_similarity(rcpt_merchant, str(tx["description"] or "")),
            )
            if used_tip_tolerance and merchant_score < 0.45:
                continue

            tx_ref_date = tx["transacted_date"] or tx["posted_date"]
            days_diff = min(
                abs((tx["posted_date"] - rcpt_date).days),
                abs((tx_ref_date - rcpt_date).days),
            )
            if days_diff > 4:
                continue
            date_score = max(0.0, 1.0 - (days_diff * 0.08))

            confidence = min(
                0.9999,
                (0.50 * amt_score) + (0.35 * merchant_score) + (0.15 * date_score),
            )
            if confidence > best_conf:
                best_conf = confidence
                best_tx_id = int(tx["id"])

        if best_tx_id is None or best_conf < 0.55:
            return (None, 0.0)

        rounded_conf = round(best_conf, 4)
        await cur.execute(
            """
            UPDATE fin.receipts
            SET matched_transaction_id = %s,
                match_confidence = %s,
                status = 'matched',
                updated_at = NOW()
            WHERE id = %s
            """,
            (best_tx_id, Decimal(f"{rounded_conf:.4f}"), receipt_id),
        )

    await conn.commit()
    return (best_tx_id, rounded_conf)


async def auto_amortize_debts(conn: Any, account_id: int | None = None) -> dict[str, Any]:
    """Apply matching outgoing Ledger payments to auto-amortizing debt accounts using exact APR math."""
    applied_events: list[dict[str, Any]] = []

    async with conn.cursor() as cur:
        params: list[Any] = []
        extra_where = ""
        if account_id is not None:
            extra_where = "AND dp.account_id = %s"
            params.append(account_id)

        await cur.execute(
            f"""
            SELECT
                dp.id AS profile_id,
                dp.account_id,
                dp.apr,
                dp.escrow_monthly,
                dp.pmi_monthly,
                dp.escrow_balance,
                dp.payment_match_pattern,
                dp.last_amortized_tx_id,
                dp.last_amortized_date,
                a.name AS account_name,
                a.current_balance
            FROM fin.debt_profiles dp
            JOIN fin.accounts a ON a.id = dp.account_id
            WHERE dp.auto_amortize = TRUE
              AND a.is_active = TRUE
              AND TRIM(dp.payment_match_pattern) <> ''
              {extra_where}
            ORDER BY dp.account_id ASC
            """,  # noqa: S608
            params,
        )
        profiles = await cur.fetchall()

        for dp in profiles:
            debt_account_id = int(dp["account_id"])
            profile_id = int(dp["profile_id"])
            pattern = str(dp["payment_match_pattern"] or "").strip()
            if not pattern:
                continue

            apr_raw = max(Decimal("0"), to_decimal(dp["apr"]))
            annual_rate = apr_raw / Decimal("100") if apr_raw > Decimal("1") else apr_raw
            escrow_monthly = max(Decimal("0"), q2(to_decimal(dp.get("escrow_monthly"))))
            pmi_monthly = max(Decimal("0"), q2(to_decimal(dp.get("pmi_monthly"))))
            escrow_pmi_total = q2(escrow_monthly + pmi_monthly)
            escrow_balance = (
                q2(to_decimal(dp["escrow_balance"])) if dp.get("escrow_balance") is not None else None
            )
            balance = abs(q2(to_decimal(dp["current_balance"])))
            cutoff_date = dp["last_amortized_date"] or date(1900, 1, 1)

            await cur.execute(
                """
                SELECT t.id, t.posted_date, t.amount, t.merchant_name, t.description
                FROM fin.transactions t
                JOIN fin.accounts a ON a.id = t.account_id
                WHERE a.is_active = TRUE
                  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
                  AND t.account_id <> %s
                  AND t.amount < 0
                  AND t.posted_date > %s
                  AND NOT EXISTS (
                      SELECT 1 FROM fin.debt_reconciliations dr
                      WHERE dr.transaction_id = t.id
                  )
                ORDER BY t.posted_date ASC, t.id ASC
                """,
                (debt_account_id, cutoff_date),
            )
            txs = await cur.fetchall()

            last_tx_id: int | None = dp["last_amortized_tx_id"]
            last_date: date | None = dp["last_amortized_date"]
            debt_changed = False

            for tx in txs:
                tx_text = f"{tx['merchant_name']} {tx['description']}".strip()
                if not _pattern_matches(pattern, tx_text):
                    continue

                payment = abs(q2(to_decimal(tx["amount"])))
                if payment <= Decimal("0"):
                    continue

                prev_balance = balance
                escrow_portion = q2(min(payment, escrow_pmi_total))
                pi_payment = q2(max(Decimal("0"), payment - escrow_portion))
                monthly_interest = q2(prev_balance * annual_rate / Decimal("12"))
                principal = q2(max(Decimal("0"), pi_payment - monthly_interest))
                new_balance = q2(max(Decimal("0"), prev_balance - principal))
                if escrow_balance is not None and escrow_monthly > Decimal("0"):
                    escrow_balance = q2(escrow_balance + min(payment, escrow_monthly))

                tx_id = int(tx["id"])
                rec_date: date = tx["posted_date"]
                label = str(tx["merchant_name"] or tx["description"] or "Ledger payment").strip()[:120]

                await cur.execute(
                    """
                    INSERT INTO fin.debt_reconciliations (
                        account_id, reconcile_date, kind, previous_balance, new_balance,
                        payment_amount, principal_paid, interest_paid, escrow_paid, transaction_id, notes
                    )
                    VALUES (%s, %s, 'auto_payment', %s, %s, %s, %s, %s, %s, %s, %s)
                    """,
                    (
                        debt_account_id,
                        rec_date,
                        prev_balance,
                        new_balance,
                        payment,
                        principal,
                        monthly_interest,
                        escrow_portion if escrow_portion > Decimal("0") else None,
                        tx_id,
                        f"Auto-amortized from {label}",
                    ),
                )
                await cur.execute(
                    """
                    INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
                    VALUES (%s, %s, %s, 'auto_amortize')
                    ON CONFLICT (account_id, snapshot_date)
                    DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
                    """,
                    (debt_account_id, rec_date, new_balance),
                )

                balance = new_balance
                last_tx_id = tx_id
                last_date = rec_date
                debt_changed = True
                applied_events.append(
                    {
                        "account_id": debt_account_id,
                        "account_name": str(dp["account_name"]),
                        "transaction_id": tx_id,
                        "reconcile_date": rec_date.isoformat(),
                        "previous_balance": prev_balance,
                        "new_balance": new_balance,
                        "payment_amount": payment,
                        "principal_paid": principal,
                        "interest_paid": monthly_interest,
                        "escrow_paid": escrow_portion,
                    }
                )

            if debt_changed:
                await cur.execute(
                    """
                    UPDATE fin.accounts
                    SET current_balance = %s, updated_at = NOW()
                    WHERE id = %s
                    """,
                    (balance, debt_account_id),
                )
                await cur.execute(
                    """
                    UPDATE fin.debt_profiles
                    SET last_amortized_tx_id = %s,
                        last_amortized_date = %s,
                        escrow_balance = COALESCE(%s, escrow_balance),
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (last_tx_id, last_date, escrow_balance, profile_id),
                )

    await conn.commit()
    return {
        "debts_checked": len(profiles),
        "payments_applied": len(applied_events),
        "events": applied_events,
    }

