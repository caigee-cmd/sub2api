package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type subsiteRepository struct{ db *sql.DB }

func NewSubsiteRepository(db *sql.DB) service.SubsiteRepository { return &subsiteRepository{db: db} }

const eligibleSubsiteGroup = `g.deleted_at IS NULL AND g.status = 'active' AND g.subscription_type = 'standard'`

// A single snapshot includes only the groups still offered by the platform.
const subsiteFields = `SELECT s.id, s.user_id, s.name, s.slug, s.contact, s.note, s.status, s.reason, s.support, s.announcement,
	s.payment_mode, s.pending_payment_mode, s.payment_mode_revision,
	s.agreement_version, s.agreement_accepted_at, s.pricing_confirmed,
	COALESCE((SELECT json_agg(json_build_object('group_id', r.group_id, 'group_name', g.name, 'supply', r.supply, 'retail', r.retail) ORDER BY g.id)
		FROM subsite_rates r JOIN groups g ON g.id = r.group_id
		WHERE r.site_id = s.id AND ` + eligibleSubsiteGroup + `), '[]')`

// Approved owners receive the logo through store settings. Do not load every
// merchant's encoded image in the administrator inbox.
const subsiteSelect = subsiteFields + `, CASE WHEN s.status='approved' THEN '' ELSE s.logo_url END FROM subsites s `

func scanSubsite(row interface{ Scan(...any) error }) (*service.Subsite, error) {
	return scanSubsiteFields(row, false)
}

func scanSubsiteFields(row interface{ Scan(...any) error }, inbox bool) (*service.Subsite, error) {
	var s service.Subsite
	var rates []byte
	fields := []any{&s.ID, &s.UserID, &s.Name, &s.Slug, &s.Contact, &s.Note, &s.Status, &s.Reason, &s.Support, &s.Announcement,
		&s.PaymentMode, &s.PendingPaymentMode, &s.PaymentModeRevision,
		&s.AgreementVersion, &s.AgreementAcceptedAt, &s.PricingConfirmed, &rates}
	if inbox {
		fields = append(fields, &s.Paused, &s.OpenPayouts, &s.AbnormalOrders)
	} else {
		fields = append(fields, &s.LogoURL)
	}
	if err := row.Scan(fields...); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(rates, &s.Rates); err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *subsiteRepository) ByUser(ctx context.Context, userID int64) (*service.Subsite, error) {
	s, err := scanSubsite(r.db.QueryRowContext(ctx, subsiteSelect+`WHERE s.user_id=$1`, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return s, err
}

func (r *subsiteRepository) List(ctx context.Context) ([]service.Subsite, []service.SubsiteGroup, error) {
	rows, err := r.db.QueryContext(ctx, subsiteFields+`, s.paused,
	    (SELECT count(*) FROM subsite_payouts WHERE site_id=s.id AND status IN ('pending','approved')),
	    (SELECT count(*) FROM subsite_orders o WHERE o.site_id=s.id AND `+abnormalSubsitePayment+`)
	    FROM subsites s ORDER BY s.id DESC`)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	sites := make([]service.Subsite, 0)
	for rows.Next() {
		s, err := scanSubsiteFields(rows, true)
		if err != nil {
			return nil, nil, err
		}
		sites = append(sites, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	available, err := r.db.QueryContext(ctx, `SELECT g.id,g.name FROM groups g WHERE `+eligibleSubsiteGroup+` ORDER BY g.id`)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = available.Close() }()
	groups := make([]service.SubsiteGroup, 0)
	for available.Next() {
		var g service.SubsiteGroup
		if err := available.Scan(&g.ID, &g.Name); err != nil {
			return nil, nil, err
		}
		groups = append(groups, g)
	}
	return sites, groups, available.Err()
}

func (r *subsiteRepository) Apply(ctx context.Context, userID int64, in service.SubsiteApplication) (*service.Subsite, error) {
	// A resubmission gets a new ID so a stale review cannot approve different details.
	s, err := scanSubsite(r.db.QueryRowContext(ctx, `
		INSERT INTO subsites (user_id,name,slug,contact,note,payment_mode,logo_url,agreement_version,agreement_accepted_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,now())
		ON CONFLICT (user_id) DO UPDATE SET id=EXCLUDED.id,name=EXCLUDED.name,slug=EXCLUDED.slug,
			payment_mode=EXCLUDED.payment_mode,logo_url=EXCLUDED.logo_url,
			agreement_version=EXCLUDED.agreement_version,agreement_accepted_at=EXCLUDED.agreement_accepted_at,
			contact=EXCLUDED.contact,note=EXCLUDED.note,status='pending',reason='',created_at=now(),updated_at=now()
		WHERE subsites.status='rejected'
		RETURNING id,user_id,name,slug,contact,note,status,reason,support,announcement,
			payment_mode,pending_payment_mode,payment_mode_revision,agreement_version,agreement_accepted_at,
			pricing_confirmed,'[]'::json,logo_url`, userID, in.Name, in.Slug, in.Contact, in.Note,
		in.PaymentMode, in.LogoURL, in.AgreementVersion))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteConflict
	}
	if isUniqueViolation(err) {
		return nil, service.ErrSubsiteSlugTaken
	}
	return s, err
}

func commitSubsite(ctx context.Context, tx *sql.Tx, id int64) (*service.Subsite, error) {
	s, err := scanSubsite(tx.QueryRowContext(ctx, subsiteSelect+`WHERE s.id=$1`, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s, nil
}

func (r *subsiteRepository) Review(ctx context.Context, siteID int64, in service.SubsiteReview) (*service.Subsite, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var id int64
	err = tx.QueryRowContext(ctx, `UPDATE subsites SET status=$2,reason=$3,updated_at=now()
		WHERE id=$1 AND status='pending' RETURNING id`, siteID, in.Decision, in.Reason).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteConflict
	}
	if err != nil {
		return nil, err
	}
	if in.Decision == service.SubsiteApproved {
		rates, err := json.Marshal(in.Rates)
		if err != nil {
			return nil, err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO subsite_rates(site_id,group_id,supply,retail)
			SELECT $1,g.id,i.supply,i.supply FROM groups g
			JOIN jsonb_to_recordset($2::jsonb) i(group_id bigint,supply numeric) ON g.id=i.group_id
			WHERE `+eligibleSubsiteGroup+` FOR SHARE OF g`, id, string(rates))
		if err != nil {
			return nil, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if n != int64(len(in.Rates)) {
			return nil, service.ErrSubsiteGroupInvalid
		}
	}
	return commitSubsite(ctx, tx, id)
}

func (r *subsiteRepository) ReviewPaymentMode(ctx context.Context, siteID int64, in service.SubsitePaymentModeReview) (*service.Subsite, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Match the exact request, including a withdrawal followed by a request
	// for the same mode. Only one administrator can decide this revision.
	var id int64
	err = tx.QueryRowContext(ctx, `UPDATE subsites s SET
		payment_mode=CASE WHEN $4='approved' THEN pending_payment_mode ELSE payment_mode END,
		pending_payment_mode='',payment_mode_revision=payment_mode_revision+1,updated_at=now()
		WHERE s.id=$1 AND s.status='approved' AND pending_payment_mode=$2 AND pending_payment_mode<>''
			AND payment_mode_revision=$3 AND $4 IN ('approved','rejected')
			AND ($4='rejected' OR $2<>'independent' OR s.independent_allowed)
			AND EXISTS(SELECT 1 FROM users u WHERE u.id=s.user_id AND u.status='active' AND u.deleted_at IS NULL)
		RETURNING id`, siteID, in.PaymentMode, in.PaymentModeRevision, in.Decision).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsitePaymentModeChanged
	}
	if err != nil {
		return nil, err
	}
	return commitSubsite(ctx, tx, id)
}

func (r *subsiteRepository) UpdateSettings(ctx context.Context, userID int64, in service.SubsiteSettings) (*service.Subsite, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var id int64
	// Serialize edits on the approved owner row until we read back the whole site.
	if in.UpdatesBrand() {
		err = tx.QueryRowContext(ctx, `UPDATE subsites SET name=$2,support=$3,announcement=$4,
			pricing_confirmed=pricing_confirmed OR $5,updated_at=now()
		WHERE user_id=$1 AND status='approved' RETURNING id`, userID, in.Name, in.Support, in.Announcement, in.UpdatesPricing()).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE subsites SET pricing_confirmed=true,updated_at=now()
  WHERE user_id=$1 AND status='approved' RETURNING id`, userID).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteNotApproved
	}
	if err != nil {
		return nil, err
	}
	if !in.UpdatesPricing() {
		return commitSubsite(ctx, tx, id)
	}
	rates, err := json.Marshal(in.Rates)
	if err != nil {
		return nil, err
	}
	// Match the complete allowlist in the same snapshot as the update. The owner
	// can neither insert an extra group nor write to the supply column.
	var eligible, matched, updated int
	err = tx.QueryRowContext(ctx, `WITH allowed AS (
		SELECT r.group_id,r.supply FROM subsite_rates r JOIN groups g ON g.id=r.group_id
		WHERE r.site_id=$1 AND `+eligibleSubsiteGroup+` FOR SHARE OF g
	), requested AS (
		SELECT a.group_id,a.supply,i.retail FROM allowed a
		JOIN jsonb_to_recordset($2::jsonb) i(group_id bigint,retail numeric,expected_supply numeric)
			ON a.group_id=i.group_id AND (i.expected_supply IS NULL OR i.expected_supply=a.supply)
	), saved AS (
		UPDATE subsite_rates r SET retail=i.retail FROM requested i
		WHERE r.site_id=$1 AND r.group_id=i.group_id AND i.retail>=i.supply RETURNING r.group_id
	) SELECT (SELECT COUNT(*) FROM allowed),(SELECT COUNT(*) FROM requested),(SELECT COUNT(*) FROM saved)`, id, string(rates)).Scan(&eligible, &matched, &updated)
	if err != nil {
		return nil, err
	}
	if eligible != len(in.Rates) || matched != eligible {
		return nil, service.ErrSubsiteGroupInvalid
	}
	if updated != matched {
		return nil, service.ErrSubsiteBelowSupply
	}
	return commitSubsite(ctx, tx, id)
}
