package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.StorefrontRepository = (*subsiteRepository)(nil)

func (r *subsiteRepository) StoreSettings(ctx context.Context, uid int64) (*service.StoreSettings, error) {
	var v service.StoreSettings
	err := r.db.QueryRowContext(ctx, `SELECT `+subsiteStatusColumns+`,payment_mode,pricing_confirmed,published,registration_open,logo_url,
 payment_instructions,payment_qr_url,custom_domain,domain_token,domain_verified_at IS NOT NULL,slug
 FROM subsites s WHERE user_id=$1 AND status='approved'`, uid).Scan(append(statusFields(&v.SubsiteOperationStatus),
		&v.PaymentMode, &v.PricingConfirmed, &v.Published, &v.RegistrationOpen, &v.LogoURL, &v.PaymentInstructions,
		&v.PaymentQRURL, &v.CustomDomain, &v.DomainToken, &v.Verified, &v.Host)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteNotApproved
	}
	v.Host += "." + service.StorefrontRoot()
	v.DailyLimitReached = v.DailyLimitUSD > 0 && v.DailySpentUSD >= v.DailyLimitUSD
	return &v, err
}
func (r *subsiteRepository) SaveStore(ctx context.Context, uid int64, in service.StoreSettings) error {
	var id int64
	// Check the persisted confirmation at the false -> true transition only.
	// Admin rate changes must not prevent other saves for an already live site.
	err := r.db.QueryRowContext(ctx, `UPDATE subsites s SET published=$2,registration_open=$3,logo_url=$4,
 payment_instructions=CASE WHEN payment_mode='independent' AND independent_allowed THEN $5 ELSE payment_instructions END,
 payment_qr_url=CASE WHEN payment_mode='independent' AND independent_allowed THEN $6 ELSE payment_qr_url END,custom_domain=$7,
 domain_token=CASE WHEN $7='' THEN '' WHEN custom_domain=$7 THEN domain_token ELSE $8 END,
 domain_verified_at=CASE WHEN custom_domain=$7 THEN domain_verified_at END,updated_at=now()
 WHERE user_id=$1 AND status='approved' AND (NOT $2 OR s.published OR (s.pricing_confirmed AND EXISTS(
 SELECT 1 FROM subsite_rates r JOIN groups g ON g.id=r.group_id WHERE r.site_id=s.id AND `+eligibleSubsiteGroup+` FOR SHARE OF g
 ))) RETURNING id`, uid, in.Published, in.RegistrationOpen, in.LogoURL, in.PaymentInstructions, in.PaymentQRURL, in.CustomDomain, in.DomainToken).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		if in.Published {
			var approved bool
			if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM subsites WHERE user_id=$1 AND status='approved')`, uid).Scan(&approved); err != nil {
				return err
			}
			if approved {
				return service.ErrSubsitePricingRequired
			}
		}
		return service.ErrSubsiteNotApproved
	}
	return err
}
func (r *subsiteRepository) VerifyStore(ctx context.Context, uid int64, domain, token string) error {
	var id int64
	err := r.db.QueryRowContext(ctx, `UPDATE subsites SET domain_verified_at=now(),updated_at=now() WHERE user_id=$1 AND status='approved' AND custom_domain=$2 AND domain_token=$3 RETURNING id`, uid, domain, token).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || isUniqueViolation(err) {
		return service.ErrStorefrontDomain
	}
	return err
}
func (r *subsiteRepository) ResolveStore(ctx context.Context, slug, host string, includeLogo bool) (*service.Storefront, error) {
	var v service.Storefront
	var rates []byte
	err := r.db.QueryRowContext(ctx, `SELECT s.id,s.name,s.slug,CASE WHEN $3 THEN s.logo_url ELSE '' END,s.support,s.announcement,
 (`+subsiteRegistrationOpen+`),(`+subsiteRechargeOpen+`),s.payment_mode,
 CASE WHEN s.payment_mode='independent' THEN s.payment_instructions ELSE '' END,
 CASE WHEN s.payment_mode='independent' THEN s.payment_qr_url ELSE '' END,
 (`+subsiteAPIEnabled+`) AND (s.payment_mode='platform' OR s.supply_balance>0 OR EXISTS(
   SELECT 1 FROM subsite_platform_lots l WHERE l.site_id=s.id AND l.remaining_usd>0)),
 COALESCE((SELECT json_agg(json_build_object('group_id',g.id,'group_name',g.name,'retail',r.retail) ORDER BY g.id) FROM subsite_rates r JOIN groups g ON g.id=r.group_id WHERE r.site_id=s.id AND `+eligibleSubsiteGroup+`),'[]')
 FROM subsites s JOIN users owner ON owner.id=s.user_id AND owner.deleted_at IS NULL AND owner.status='active'
 WHERE s.status='approved' AND s.published AND (s.slug=$1 OR ($1='' AND s.domain_verified_at IS NOT NULL AND s.custom_domain=$2))`, slug, host, includeLogo).Scan(&v.ID, &v.Name, &v.Slug, &v.LogoURL, &v.Support, &v.Announcement, &v.RegistrationOpen, &v.RechargeOpen, &v.PaymentMode, &v.PaymentInstructions, &v.PaymentQRURL, &v.Available, &rates)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrStorefrontUnavailable
	}
	if err != nil {
		return nil, err
	}
	if !v.RechargeOpen {
		v.PaymentInstructions, v.PaymentQRURL = "", ""
	}
	return &v, json.Unmarshal(rates, &v.Rates)
}
func (r *subsiteRepository) StoreAccount(ctx context.Context, siteID int64, email string) (int64, string, error) {
	var id int64
	var hash string
	err := r.db.QueryRowContext(ctx, `SELECT id,password_hash FROM subsite_customers WHERE site_id=$1 AND lower(email)=$2 AND status='active'`, siteID, email).Scan(&id, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", service.ErrStorefrontLogin
	}
	return id, hash, err
}
func (r *subsiteRepository) NewStoreAccount(ctx context.Context, siteID int64, email, hash, alias string) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var uid, id int64
	// The system record cannot authenticate with the storefront password via main login.
	err = tx.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,restrict_public_groups,balance_notify_enabled)
 SELECT $2,'!',true,false FROM subsites s WHERE id=$1 AND status='approved' AND published AND `+subsiteRegistrationOpen+` FOR SHARE RETURNING id`, siteID, alias).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, service.ErrStorefrontClosed
	}
	if err != nil {
		return 0, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO subsite_customers(site_id,user_id,email,password_hash,label) VALUES($1,$2,$3,$4,left($3,40)) RETURNING id`, siteID, uid, email, hash).Scan(&id)
	if isUniqueViolation(err) {
		return 0, service.ErrStorefrontEmail
	}
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO user_allowed_groups(user_id,group_id) SELECT $1,group_id FROM subsite_rates WHERE site_id=$2`, uid, siteID)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}
func (r *subsiteRepository) StartStoreSession(ctx context.Context, siteID, id int64, host, hash string, token []byte) error {
	var cid int64
	err := r.db.QueryRowContext(ctx, `WITH stale AS (DELETE FROM subsite_sessions WHERE customer_id=$2 AND (expires_at<=now() OR token_hash IN (SELECT token_hash FROM subsite_sessions WHERE customer_id=$2 ORDER BY created_at DESC OFFSET 9)))
 INSERT INTO subsite_sessions(customer_id,host,token_hash,expires_at) SELECT id,$3,$5,now()+$6*interval '1 second' FROM subsite_customers WHERE site_id=$1 AND id=$2 AND password_hash=$4 AND status='active' FOR SHARE RETURNING customer_id`, siteID, id, host, hash, token, service.StoreSessionSeconds).Scan(&cid)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrStorefrontLogin
	}
	return err
}
func (r *subsiteRepository) StoreSession(ctx context.Context, siteID int64, host string, token []byte) (*service.StorefrontUser, error) {
	var v service.StorefrontUser
	err := r.db.QueryRowContext(ctx, `SELECT c.id,c.site_id,c.user_id,c.email,u.balance FROM subsite_sessions t JOIN subsite_customers c ON c.id=t.customer_id JOIN subsites s ON s.id=c.site_id AND s.status='approved' AND s.published JOIN users u ON u.id=c.user_id
 WHERE t.token_hash=$3 AND t.host=$2 AND t.expires_at>now() AND c.site_id=$1 AND c.email IS NOT NULL AND c.status='active' AND u.deleted_at IS NULL AND u.status='active'`, siteID, host, token).Scan(&v.ID, &v.SiteID, &v.UserID, &v.Email, &v.Balance)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrStorefrontSession
	}
	return &v, err
}
func (r *subsiteRepository) EndStoreSession(ctx context.Context, token []byte) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM subsite_sessions WHERE token_hash=$1`, token)
	return err
}
func (r *subsiteRepository) ChangeStorePassword(ctx context.Context, id int64, old, next string, keep []byte) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `UPDATE subsite_customers SET password_hash=$3 WHERE id=$1 AND password_hash=$2 AND status='active' RETURNING id`, id, old, next).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrStorefrontSession
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM subsite_sessions WHERE customer_id=$1 AND token_hash<>$2`, id, keep); err != nil {
		return err
	}
	return tx.Commit()
}
func (r *subsiteRepository) StoreKeys(ctx context.Context, id, uid int64) ([]service.StorefrontKey, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT a.id,a.name,k.group_id,'••••'||right(a.key,6),a.created_at FROM api_keys a JOIN subsite_customer_keys k ON k.api_key_id=a.id WHERE k.customer_id=$1 AND a.user_id=$2 AND a.deleted_at IS NULL ORDER BY a.id DESC`, id, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []service.StorefrontKey{}
	for rows.Next() {
		var item service.StorefrontKey
		if err = rows.Scan(&item.ID, &item.Name, &item.GroupID, &item.MaskedKey, &item.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
