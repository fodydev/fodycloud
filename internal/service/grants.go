// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/plans"
)

// Plan grants give a plan without an admin: to the accounts whose verified
// email is at a school's domain (or a subdomain of it), or to whoever redeems
// a partner code. Rules shared by both:
//   - a grant only applies to an account on the default plan, so it never
//     replaces a plan an admin assigned;
//   - the plan lasts until the grant's valid_until (a school year ends on a
//     date), then ExpireSubscriptions and the reminders work as usual;
//   - uses are counted under a row lock, so max_uses holds under concurrency;
//   - the change is audited in plan_changes like an admin's, with no admin.
//
// A code is shown once, when it is created; only its SHA-256 is stored.

// Grant is a plan grant, as admins see it.
type Grant struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"`                // "domain" or "code"
	Domain     string     `json:"domain,omitempty"`    // kind "domain"
	CodeHint   string     `json:"code_hint,omitempty"` // kind "code": its first characters
	Code       string     `json:"code,omitempty"`      // only in CreateGrant's answer
	Plan       string     `json:"plan"`
	ValidUntil time.Time  `json:"valid_until"`
	MaxUses    *int       `json:"max_uses"` // nil = unlimited
	Uses       int        `json:"uses"`
	Note       string     `json:"note"`
	CreatedAt  time.Time  `json:"created_at"`
	DisabledAt *time.Time `json:"disabled_at"`
}

// Active reports whether the grant can still be used.
func (g *Grant) Active(now time.Time) bool {
	return g.DisabledAt == nil && g.ValidUntil.After(now) && (g.MaxUses == nil || g.Uses < *g.MaxUses)
}

// NewGrant is an admin's request for a grant.
type NewGrant struct {
	Kind       string    `json:"kind"`
	Domain     string    `json:"domain"`
	Plan       string    `json:"plan"`
	ValidUntil time.Time `json:"valid_until"`
	MaxUses    int       `json:"max_uses"` // 0 = unlimited
	Note       string    `json:"note"`
}

var domainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// publicMail are addresses anyone can get: granting a plan to them would
// grant it to everyone.
var publicMail = map[string]bool{
	"gmail.com": true, "googlemail.com": true, "outlook.com": true, "hotmail.com": true, "live.com": true,
	"yahoo.com": true, "icloud.com": true, "me.com": true, "proton.me": true, "protonmail.com": true,
	"gmx.com": true, "gmx.net": true, "mail.com": true, "aol.com": true, "yandex.com": true, "zoho.com": true,
}

// grantCodeChars has no 0/O or 1/I, which are easy to mistype.
const grantCodeChars = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

const grantCodeLen = 16 // 80 bits

// newGrantCode returns a random code, grouped by four: ABCD-EFGH-JKLM-NPQR.
func newGrantCode() (string, error) {
	b := make([]byte, grantCodeLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	var sb strings.Builder
	for i, c := range b {
		if i > 0 && i%4 == 0 {
			sb.WriteByte('-')
		}
		sb.WriteByte(grantCodeChars[int(c)%len(grantCodeChars)]) // 256 is a multiple of 32: no bias
	}
	return sb.String(), nil
}

// normalizeGrantCode removes the dashes and spaces a student may type and
// upper-cases the rest; "" when it can't be a code.
func normalizeGrantCode(code string) string {
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	if len(code) != grantCodeLen {
		return ""
	}
	for _, c := range code {
		if !strings.ContainsRune(grantCodeChars, c) {
			return ""
		}
	}
	return code
}

func hashGrantCode(normalized string) string {
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// emailDomains returns the domains a grant may match for an email: its own
// and each parent with a dot, most specific first ("a.uni.edu", "uni.edu").
func emailDomains(email string) []string {
	at := strings.LastIndexByte(email, '@')
	if at < 0 {
		return nil
	}
	d := strings.ToLower(email[at+1:])
	var out []string
	for strings.Contains(d, ".") {
		out = append(out, d)
		d = d[strings.IndexByte(d, '.')+1:]
	}
	return out
}

const grantColumns = `id, kind, value, hint, plan, valid_until, max_uses, uses, note, created_at, disabled_at`

func scanGrant(row pgx.Row) (*Grant, error) {
	var g Grant
	var value string
	if err := row.Scan(&g.ID, &g.Kind, &value, &g.CodeHint, &g.Plan, &g.ValidUntil, &g.MaxUses, &g.Uses, &g.Note, &g.CreatedAt, &g.DisabledAt); err != nil {
		return nil, err
	}
	if g.Kind == "domain" {
		g.Domain = value
	}
	return &g, nil
}

// CreateGrant creates a grant. For a code, the answer carries the code: it
// is never shown again.
func (s *Service) CreateGrant(ctx context.Context, ad *auth.Admin, in NewGrant) (*Grant, error) {
	if err := requireAdmin(ad); err != nil {
		return nil, err
	}
	if _, ok := s.Plans.Get(in.Plan); !ok || in.Plan == plans.Default {
		return nil, invalid("choose a plan other than %s (available: %s)", plans.Default, strings.Join(s.Plans.Names(), ", "))
	}
	if !in.ValidUntil.After(s.now()) {
		return nil, invalid("valid_until must be in the future")
	}
	if in.MaxUses < 0 {
		return nil, invalid("max_uses must be 0 (unlimited) or more")
	}
	if len(in.Note) > 200 {
		return nil, invalid("the note is too long (200 characters at most)")
	}
	var value, hint, code string
	switch in.Kind {
	case "domain":
		if !s.RequireVerification {
			return nil, invalid("school domains need email delivery, so that students prove they own their address: configure SMTP first, or use codes")
		}
		value = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(in.Domain)), "@")
		if len(value) > 253 || !domainRe.MatchString(value) {
			return nil, invalid("%q is not a domain name (e.g. university.example)", in.Domain)
		}
		if publicMail[value] {
			return nil, invalid("%s gives addresses to anyone: it can't be a school domain", value)
		}
	case "code":
		var err error
		if code, err = newGrantCode(); err != nil {
			return nil, err
		}
		value, hint = hashGrantCode(normalizeGrantCode(code)), code[:4]
	default:
		return nil, invalid(`kind must be "domain" or "code"`)
	}
	var maxUses *int
	if in.MaxUses > 0 {
		maxUses = &in.MaxUses
	}
	var by *int64
	if ad.ID != 0 {
		by = &ad.ID
	}
	g, err := scanGrant(s.DB.QueryRow(ctx, `INSERT INTO plan_grants(kind, value, hint, plan, valid_until, max_uses, note, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+grantColumns,
		in.Kind, value, hint, in.Plan, in.ValidUntil, maxUses, strings.TrimSpace(in.Note), by))
	if pe := (*pgconn.PgError)(nil); errors.As(err, &pe) && pe.Code == "23505" {
		return nil, invalid("%s already has an active grant: disable it first", value)
	}
	if err != nil {
		return nil, err
	}
	g.Code = code
	s.event(ctx, "plan grant created", "grant", g.ID, "kind", g.Kind, "plan", g.Plan, "admin_id", ad.ID)
	return g, nil
}

// ListGrants lists the grants, active ones first.
func (s *Service) ListGrants(ctx context.Context, ad *auth.Admin) ([]*Grant, error) {
	if err := requireAdmin(ad); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `SELECT `+grantColumns+` FROM plan_grants
		ORDER BY disabled_at IS NOT NULL, valid_until < now(), created_at DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Grant
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// DisableGrant stops a grant from being used. Plans it already gave keep
// their end date.
func (s *Service) DisableGrant(ctx context.Context, ad *auth.Admin, id int64) error {
	if err := requireAdmin(ad); err != nil {
		return err
	}
	tag, err := s.DB.Exec(ctx, `UPDATE plan_grants SET disabled_at=now() WHERE id=$1 AND disabled_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	s.event(ctx, "plan grant disabled", "grant", id, "admin_id", ad.ID)
	return nil
}

// errHasPlan: the account isn't on the default plan, so no grant applies.
var errHasPlan = errors.New("the account already has a plan")

// grantPlan gives userID the plan of the first usable grant of kind whose
// value is in values (most specific first), if the account is on the
// default plan. It returns the grant used, or nil when none applies.
func (s *Service) grantPlan(ctx context.Context, userID int64, kind string, values []string) (*Grant, error) {
	if len(values) == 0 {
		return nil, nil
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var email string
	var hasPlan bool
	err = tx.QueryRow(ctx, `SELECT email, EXISTS(SELECT 1 FROM subscriptions WHERE user_id=$1) FROM users WHERE id=$1 FOR UPDATE`,
		userID).Scan(&email, &hasPlan)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if hasPlan {
		return nil, errHasPlan
	}
	// The order keeps the most specific domain (values is in that order).
	g, err := scanGrant(tx.QueryRow(ctx, `SELECT `+grantColumns+` FROM plan_grants
		WHERE kind=$1 AND value = ANY($2) AND disabled_at IS NULL AND valid_until > $3 AND (max_uses IS NULL OR uses < max_uses)
		ORDER BY array_position($2, value) LIMIT 1 FOR UPDATE`, kind, values, s.now()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE plan_grants SET uses=uses+1 WHERE id=$1`, g.ID); err != nil {
		return nil, err
	}
	g.Uses++
	reason := fmt.Sprintf("your school email (%s)", g.Domain)
	note := fmt.Sprintf("school domain %s (grant #%d)", g.Domain, g.ID)
	if kind == "code" {
		reason = "a partner code"
		note = fmt.Sprintf("partner code %s… (grant #%d)", g.CodeHint, g.ID)
	}
	if err := writePlanTx(ctx, tx, userID, g.Plan, &g.ValidUntil, nil, note); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.event(ctx, "plan granted", "user_id", userID, "grant", g.ID, "plan", g.Plan)
	s.mail(ctx, email, "plan-granted", map[string]any{"Plan": g.Plan, "Until": g.ValidUntil.Format(time.DateOnly),
		"Reason": reason, "URL": s.PublicURL + "/account"})
	if err := s.ApplyPlan(ctx, userID); err != nil { // the plan is granted: enforced again on the next change
		s.Log.Error("apply granted plan", "user_id", userID, "err", err)
	}
	return g, nil
}

// GrantByEmail gives an account the plan of its email's school domain, if
// one applies. Called when an email is proven: confirmed, reset, changed,
// from a forge, or trusted (sign-up without email delivery is not proof, so
// nothing is granted then). It never fails the caller's action: errors are
// logged.
func (s *Service) GrantByEmail(ctx context.Context, userID int64) {
	if !s.RequireVerification {
		return
	}
	var email string
	if err := s.DB.QueryRow(ctx, `SELECT email FROM users WHERE id=$1 AND email_verified_at IS NOT NULL`, userID).Scan(&email); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			s.Log.Error("school domain grant", "user_id", userID, "err", err)
		}
		return
	}
	if _, err := s.grantPlan(ctx, userID, "domain", emailDomains(email)); err != nil && !errors.Is(err, errHasPlan) {
		s.Log.Error("school domain grant", "user_id", userID, "err", err)
	}
}

// RedeemCode gives the signed-in student the plan of a partner code.
func (s *Service) RedeemCode(ctx context.Context, u *auth.User, code string) (*PlanInfo, error) {
	if err := requireWrite(u); err != nil {
		return nil, err
	}
	if s.RequireVerification && !u.EmailVerified {
		return nil, fmt.Errorf("%w: confirm your email address first (check your inbox, or resend the link from the dashboard)", ErrForbidden)
	}
	if s.GrantLimiter != nil {
		if ok, wait := s.GrantLimiter.Allow(fmt.Sprint(u.ID)); !ok {
			return nil, &QuotaError{Msg: fmt.Sprintf("too many codes tried, try again in %s", wait.Round(time.Minute))}
		}
	}
	errBad := invalid("this code isn't valid, or it has expired or been used up: check it with whoever gave it to you")
	n := normalizeGrantCode(code)
	if n == "" {
		return nil, errBad
	}
	g, err := s.grantPlan(ctx, u.ID, "code", []string{hashGrantCode(n)})
	if errors.Is(err, errHasPlan) {
		info, ierr := s.planInfo(ctx, u.ID)
		if ierr != nil {
			return nil, ierr
		}
		return nil, invalid("your account already has the %s plan: a code only applies to an account on the %s plan", info.Plan, plans.Default)
	}
	if err != nil {
		return nil, err
	}
	if g == nil {
		return nil, errBad
	}
	return s.planInfo(ctx, u.ID)
}
