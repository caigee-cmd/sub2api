package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *subsiteRepository) IssueInvite(ctx context.Context, ownerID int64, label string, digest []byte) (time.Time, error) {
	var expires time.Time
	err := r.db.QueryRowContext(ctx, `WITH owner AS (SELECT id FROM subsites s WHERE user_id=$1 AND status='approved' AND `+subsiteRegistrationOpen+` FOR SHARE),
 expired AS (DELETE FROM subsite_invites WHERE site_id IN (SELECT id FROM owner) AND expires_at<=now())
 INSERT INTO subsite_invites(token_hash,site_id,label,expires_at) SELECT $2,id,$3,now()+interval '24 hours' FROM owner RETURNING expires_at`, ownerID, digest, label).Scan(&expires)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, service.ErrSubsiteNotApproved
	}
	return expires, err
}

func (r *subsiteRepository) PreviewInvite(ctx context.Context, userID int64, digest []byte) (string, string, error) {
	var name, slug string
	var joined bool
	err := r.db.QueryRowContext(ctx, `SELECT s.name,s.slug,EXISTS (SELECT 1 FROM subsite_customers c WHERE c.site_id=s.id AND c.user_id=$2)
 FROM subsite_invites i JOIN subsites s ON i.site_id=s.id
 WHERE i.token_hash=$1 AND i.expires_at>now() AND s.status='approved' AND s.user_id<>$2 AND `+subsiteRegistrationOpen, digest, userID).Scan(&name, &slug, &joined)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", service.ErrSubsiteInvite
	}
	if err != nil {
		return "", "", err
	}
	if joined {
		return "", "", service.ErrSubsiteMemberExists
	}
	return name, slug, nil
}

func (r *subsiteRepository) RedeemInvite(ctx context.Context, userID int64, digest []byte) (int64, string, error) {
	// Delete and join are one statement. A concurrent redemption sees no invite;
	// a duplicate member cannot reset a pause or overwrite the owner's label.
	var id int64
	var name string
	err := r.db.QueryRowContext(ctx, `WITH eligible AS (
 SELECT s.id,s.name FROM subsites s JOIN subsite_invites i ON i.site_id=s.id
 WHERE i.token_hash=$1 AND s.status='approved' AND s.user_id<>$2 AND `+subsiteRegistrationOpen+` FOR SHARE OF s
 ), invite AS (
 DELETE FROM subsite_invites i USING eligible s
 WHERE i.token_hash=$1 AND i.expires_at>now() AND s.id=i.site_id
 RETURNING i.site_id,i.label,s.name
 ), joined AS (
 INSERT INTO subsite_customers(site_id,user_id,label) SELECT site_id,$2,label FROM invite RETURNING id
 ) SELECT joined.id,invite.name FROM joined CROSS JOIN invite`, digest, userID).Scan(&id, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", service.ErrSubsiteInvite
	}
	if isUniqueViolation(err) {
		return 0, "", service.ErrSubsiteMemberExists
	}
	return id, name, err
}

func (r *subsiteRepository) Memberships(ctx context.Context, userID int64) ([]service.SubsiteMembership, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT c.id,s.name,s.support,s.announcement,c.status,
 (SELECT COUNT(*) FROM subsite_customer_keys k JOIN api_keys a ON a.id=k.api_key_id AND a.user_id=c.user_id WHERE k.customer_id=c.id AND a.deleted_at IS NULL),
 COALESCE((SELECT json_agg(json_build_object('id',g.id,'name',g.name) ORDER BY g.id)
 FROM subsite_rates r JOIN groups g ON r.group_id=g.id WHERE r.site_id=s.id AND c.status='active' AND `+subsiteAPIEnabled+` AND `+eligibleSubsiteGroup+`),'[]')
 FROM subsite_customers c JOIN subsites s ON c.site_id=s.id AND s.status='approved' WHERE c.user_id=$1 ORDER BY c.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]service.SubsiteMembership, 0)
	for rows.Next() {
		var m service.SubsiteMembership
		var groups []byte
		if err := rows.Scan(&m.ID, &m.SiteName, &m.Support, &m.Announcement, &m.Status, &m.KeyCount, &groups); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(groups, &m.Groups); err != nil {
			return nil, err
		}
		items = append(items, m)
	}
	return items, rows.Err()
}

func (r *subsiteRepository) SetCustomerLabel(ctx context.Context, ownerID, customerID int64, label string) error {
	var id int64
	err := r.db.QueryRowContext(ctx, `UPDATE subsite_customers c SET label=$3 FROM subsites s
 WHERE c.id=$2 AND c.site_id=s.id AND s.user_id=$1 AND s.status='approved' RETURNING c.id`, ownerID, customerID, label).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteCustomer
	}
	return err
}

func (r *subsiteRepository) SetCustomerStatus(ctx context.Context, ownerID, customerID int64, status string) error {
	var id int64
	err := r.db.QueryRowContext(ctx, `UPDATE subsite_customers c SET status=$3 FROM subsites s
 WHERE c.id=$2 AND c.site_id=s.id AND s.user_id=$1 AND s.status='approved' RETURNING c.id`, ownerID, customerID, status).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteCustomer
	}
	return err
}

func ownedSubsite(ctx context.Context, tx *sql.Tx, ownerID int64) (int64, error) {
	var siteID int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM subsites WHERE user_id=$1 AND status='approved'`, ownerID).Scan(&siteID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, service.ErrSubsiteNotApproved
	}
	return siteID, err
}

// Always attribute by immutable membership + key + actual caller. A member's
// personal and other-site calls must never enter either report or totals.
const subsiteLogJoin = ` JOIN usage_logs l ON l.api_key_id=k.api_key_id AND l.user_id=c.user_id AND l.created_at>=k.created_at `
const subsiteTokens = `l.input_tokens::bigint+l.output_tokens+l.cache_creation_tokens+l.cache_read_tokens`

func (r *subsiteRepository) Customers(ctx context.Context, ownerID int64, q service.SubsiteReportQuery) (*service.SubsiteCustomerPage, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	siteID, err := ownedSubsite(ctx, tx, ownerID)
	if err != nil {
		return nil, err
	}
	out := &service.SubsiteCustomerPage{Items: []service.SubsiteCustomer{}, Page: q.Page, PageSize: q.PageSize}
	const filter = ` FROM subsite_customers WHERE site_id=$1 AND ($2='' OR strpos(lower(label),lower($2))>0 OR strpos(lower(email),lower($2))>0) `
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*)`+filter, siteID, q.Search).Scan(&out.Total); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `WITH page AS (SELECT *`+filter+` ORDER BY id DESC LIMIT $3 OFFSET $4)
 SELECT c.id,c.label,c.status,c.created_at,
 (SELECT COUNT(*) FROM subsite_customer_keys sk JOIN api_keys a ON sk.api_key_id=a.id AND a.user_id=c.user_id WHERE sk.customer_id=c.id AND a.deleted_at IS NULL),
 stats.requests,stats.tokens,stats.cost,stats.last_used,COALESCE(c.email,''),CASE WHEN c.email IS NOT NULL THEN wallet.balance END
 FROM page c JOIN users wallet ON wallet.id=c.user_id CROSS JOIN LATERAL (
 SELECT COUNT(*) AS requests,COALESCE(SUM(`+subsiteTokens+`),0) AS tokens,COALESCE(SUM(l.actual_cost),0) AS cost,MAX(l.created_at) AS last_used
 FROM subsite_customer_keys k `+subsiteLogJoin+` WHERE k.customer_id=c.id AND l.created_at>=now()-$5::int*interval '24 hours'
 ) stats ORDER BY c.id DESC`, siteID, q.Search, q.PageSize, (q.Page-1)*q.PageSize, q.Days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c service.SubsiteCustomer
		if err := rows.Scan(&c.ID, &c.Label, &c.Status, &c.CreatedAt, &c.KeyCount, &c.Requests, &c.Tokens, &c.ActualCost, &c.LastUsedAt, &c.Email, &c.Balance); err != nil {
			return nil, err
		}
		out.Items = append(out.Items, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

func (r *subsiteRepository) OwnerUsage(ctx context.Context, ownerID int64, q service.SubsiteReportQuery) (*service.SubsiteUsagePage, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	siteID, err := ownedSubsite(ctx, tx, ownerID)
	if err != nil {
		return nil, err
	}
	var label string
	if q.CustomerID != 0 {
		err = tx.QueryRowContext(ctx, `SELECT label FROM subsite_customers WHERE id=$1 AND site_id=$2`, q.CustomerID, siteID).Scan(&label)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrSubsiteCustomer
		}
		if err != nil {
			return nil, err
		}
	}
	return siteReport(ctx, tx, siteID, q, label, true)
}

func (r *subsiteRepository) MemberUsage(ctx context.Context, userID, membershipID int64, q service.SubsiteReportQuery) (*service.SubsiteUsagePage, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var siteID int64
	err = tx.QueryRowContext(ctx, `SELECT s.id FROM subsite_customers c JOIN subsites s ON s.id=c.site_id
 WHERE c.id=$1 AND c.user_id=$2 AND s.status='approved'`, membershipID, userID).Scan(&siteID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteCustomer
	}
	if err != nil {
		return nil, err
	}
	q.CustomerID = membershipID
	return siteReport(ctx, tx, siteID, q, "", false)
}

func siteReport(ctx context.Context, tx *sql.Tx, siteID int64, q service.SubsiteReportQuery, label string, owner bool) (*service.SubsiteUsagePage, error) {
	const from = ` FROM subsite_customers c JOIN subsite_customer_keys k ON k.customer_id=c.id ` + subsiteLogJoin + ` WHERE c.site_id=$1 AND ($2::bigint=0 OR c.id=$2) AND l.created_at>=now()-$3::int*interval '24 hours' `
	out := &service.SubsiteUsagePage{Items: []service.SubsiteUsageEntry{}, Page: q.Page, PageSize: q.PageSize, CustomerLabel: label}
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(`+subsiteTokens+`),0),COALESCE(SUM(l.actual_cost),0)`+from, siteID, q.CustomerID, q.Days).Scan(&out.Total, &out.Summary.Tokens, &out.Summary.ActualCost)
	if err != nil {
		return nil, err
	}
	out.Summary.Requests = out.Total
	rows, err := tx.QueryContext(ctx, `SELECT l.id,c.id,CASE WHEN $4 THEN c.label ELSE '' END,COALESCE(NULLIF(l.requested_model,''),l.model),l.created_at,l.input_tokens,l.output_tokens,l.cache_creation_tokens::bigint+l.cache_read_tokens,l.actual_cost`+from+`ORDER BY l.created_at DESC,l.id DESC LIMIT $5 OFFSET $6`, siteID, q.CustomerID, q.Days, owner, q.PageSize, (q.Page-1)*q.PageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var entry service.SubsiteUsageEntry
		if err := rows.Scan(&entry.ID, &entry.CustomerID, &entry.CustomerLabel, &entry.Model, &entry.CreatedAt, &entry.InputTokens, &entry.OutputTokens, &entry.CacheTokens, &entry.ActualCost); err != nil {
			return nil, err
		}
		out.Items = append(out.Items, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// A key is issued and bound in the same statement. Lock the membership until
// both inserts commit so a concurrent pause cannot leave an unbound credential.
const customerKeyScope = ` FROM subsite_customers c
 JOIN subsites s ON s.id=c.site_id AND s.status='approved'
 JOIN subsite_rates r ON r.site_id=s.id AND r.group_id=$3
 JOIN groups g ON g.id=r.group_id
 JOIN users u ON u.id=c.user_id AND u.status='active' AND u.deleted_at IS NULL `

const customerKeyAllowed = ` c.status='active' AND ` + subsiteAPIEnabled + `
 AND (c.email IS NULL OR (s.published AND EXISTS (
 SELECT 1 FROM users owner WHERE owner.id=s.user_id AND owner.status='active' AND owner.deleted_at IS NULL))) AND ` + eligibleSubsiteGroup + `
 AND ((NOT g.is_exclusive AND NOT u.restrict_public_groups) OR EXISTS (
 SELECT 1 FROM user_allowed_groups ug WHERE ug.user_id=c.user_id AND ug.group_id=g.id)) `

func (r *subsiteRepository) CreateCustomerKey(ctx context.Context, userID, membershipID, groupID int64, key string) (int64, string, error) {
	var id int64
	var name string
	err := r.db.QueryRowContext(ctx, `WITH allowed AS (
 SELECT c.id,c.user_id,g.id AS group_id,s.slug `+customerKeyScope+`
 WHERE c.user_id=$1 AND c.id=$2 AND `+customerKeyAllowed+` FOR SHARE OF c, s, r, g, u
 ), issued AS (
 INSERT INTO api_keys(user_id,key,name,group_id,status)
 SELECT user_id,$4,slug || ' / #' || group_id::text,group_id,'active' FROM allowed RETURNING id,name,group_id
 ), bound AS (
 INSERT INTO subsite_customer_keys(api_key_id,customer_id,group_id)
 SELECT i.id,a.id,i.group_id FROM issued i CROSS JOIN allowed a RETURNING api_key_id
 ) SELECT i.id,i.name FROM issued i JOIN bound b ON b.api_key_id=i.id`, userID, membershipID, groupID, key).Scan(&id, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", service.ErrSubsiteAccess
	}
	return id, name, err
}

func (r *subsiteRepository) CustomerKeyAccess(ctx context.Context, keyID, userID, groupID int64) (*service.SubsiteKeyBilling, bool, error) {
	var storefront bool
	var site service.SubsiteKeyBilling
	err := r.db.QueryRowContext(ctx, `SELECT c.email IS NOT NULL,s.id,c.id,g.id,s.slug,
 CASE WHEN s.domain_verified_at IS NOT NULL THEN s.custom_domain ELSE '' END,
 r.retail,r.supply,u.balance,s.supply_balance,
 COALESCE((SELECT sum(l.remaining_usd) FROM subsite_platform_lots l
   WHERE l.site_id=s.id AND l.customer_id=c.id AND l.remaining_usd>0),0) `+customerKeyScope+`
 JOIN subsite_customer_keys k ON k.customer_id=c.id AND k.group_id=g.id
 JOIN api_keys a ON a.id=k.api_key_id AND a.group_id=k.group_id AND a.user_id=c.user_id
 WHERE k.api_key_id=$1 AND c.user_id=$2 AND a.deleted_at IS NULL AND a.status='active' AND `+customerKeyAllowed, keyID, userID, groupID).Scan(
		&storefront, &site.SiteID, &site.CustomerID, &site.GroupID, &site.Slug, &site.CustomDomain,
		&site.Retail, &site.Supply, &site.CustomerBalance, &site.SupplyBalance, &site.PlatformBalance)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil || !storefront {
		return nil, err == nil, err
	}
	return &site, true, nil
}
