//go:build unit

package repository

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestSubsiteApplicationLifecycle(t *testing.T) {
	db := subsiteCustomerDB(t)
	_, err := db.Exec(`DELETE FROM subsites;
		INSERT INTO groups(id,name,status,subscription_type,deleted_at) VALUES
			(3,'C','active','standard',NULL), (4,'D','inactive','standard',NULL),
			(5,'E','active','subscription',NULL), (6,'F','active','standard',now());`)
	require.NoError(t, err)

	ctx := context.Background()
	s := service.NewSubsiteService(NewSubsiteRepository(db))
	empty, err := s.ByUser(ctx, 1)
	require.NoError(t, err)
	require.Nil(t, empty)
	in := service.SubsiteApplication{Name: " 分站 ", Contact: "contact", Slug: "demo", AgreementVersion: service.SubsiteAgreementVersion, LogoURL: "https://example.test/old.png"}
	first, err := s.Apply(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, "分站", first.Name)
	require.Equal(t, "pending", first.Status)
	require.Equal(t, "platform", first.PaymentMode)
	require.Equal(t, in.LogoURL, first.LogoURL)
	require.Equal(t, service.SubsiteAgreementVersion, first.AgreementVersion)
	require.NotNil(t, first.AgreementAcceptedAt)
	require.Empty(t, first.PendingPaymentMode)
	require.NotNil(t, first.Rates)
	_, err = s.Apply(ctx, 1, in)
	require.ErrorIs(t, err, service.ErrSubsiteConflict)
	_, err = s.Apply(ctx, 2, in)
	require.ErrorIs(t, err, service.ErrSubsiteSlugTaken)
	rejected, err := s.Review(ctx, first.ID, service.SubsiteReview{Decision: service.SubsiteRejected, Reason: "请补充资料"})
	require.NoError(t, err)
	require.Equal(t, "请补充资料", rejected.Reason)
	draft, err := s.ByUser(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, in.LogoURL, draft.LogoURL)
	_, err = s.Apply(ctx, 2, in)
	require.NoError(t, err, "a rejection releases the slug")
	in.Slug = "new-demo"
	in.PaymentMode = service.SubsitePaymentIndependent
	in.AgreementVersion = ""
	_, err = s.Apply(ctx, 1, in)
	require.ErrorIs(t, err, service.ErrSubsiteAgreementRequired)
	in.AgreementVersion = service.SubsiteAgreementVersion
	var logo bytes.Buffer
	require.NoError(t, png.Encode(&logo, image.NewNRGBA(image.Rect(0, 0, 5, 5))))
	in.LogoURL = "data:" + "image/png;base64," + base64.StdEncoding.EncodeToString(logo.Bytes())
	pending, err := s.Apply(ctx, 1, in)
	require.NoError(t, err)
	require.NotEqual(t, first.ID, pending.ID)
	require.Equal(t, in.LogoURL, pending.LogoURL)
	require.NotNil(t, pending.AgreementAcceptedAt)
	require.True(t, pending.AgreementAcceptedAt.After(*first.AgreementAcceptedAt))
	draft, err = s.ByUser(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, pending, draft)
	require.Empty(t, pending.Reason)
	sites, groups, err := s.List(ctx)
	require.NoError(t, err)
	require.Len(t, sites, 2)
	for _, site := range sites {
		require.Empty(t, site.LogoURL)
	}
	require.Len(t, groups, 3)
	approve := service.SubsiteReview{Decision: service.SubsiteApproved, Rates: []service.SubsiteSupply{{GroupID: 1, Supply: 0.1234}, {GroupID: 2, Supply: 1}}}
	_, err = s.Review(ctx, first.ID, approve)
	require.ErrorIs(t, err, service.ErrSubsiteConflict, "stale review after resubmission")
	_, err = s.Review(ctx, pending.ID, service.SubsiteReview{Decision: service.SubsiteApproved, Rates: []service.SubsiteSupply{{GroupID: 1, Supply: 1}, {GroupID: 5, Supply: 1}}})
	require.ErrorIs(t, err, service.ErrSubsiteGroupInvalid)
	approved, err := s.Review(ctx, pending.ID, approve)
	require.NoError(t, err)
	require.Equal(t, service.SubsiteApproved, approved.Status)
	require.Equal(t, "independent", approved.PaymentMode)
	require.Empty(t, approved.LogoURL)
	require.False(t, approved.PricingConfirmed)
	store, err := s.StoreSettings(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, in.LogoURL, store.LogoURL)
	require.False(t, store.PricingConfirmed)
	store.PricingConfirmed = true
	store.Published = true
	_, err = s.SaveStore(ctx, 1, *store)
	require.ErrorIs(t, err, service.ErrSubsitePricingRequired, "the store PUT cannot confirm prices")
	require.Len(t, approved.Rates, 2)
	require.Equal(t, 0.1234, approved.Rates[0].Retail)
	_, err = s.Review(ctx, pending.ID, approve)
	require.ErrorIs(t, err, service.ErrSubsiteConflict)

	settings := service.SubsiteSettings{Name: " 新站名 ", Support: "help", Announcement: "消息", Rates: []service.SubsiteRetail{{GroupID: 1, Retail: 1.5}, {GroupID: 2, Retail: 2}}}
	_, err = s.UpdateSettings(ctx, 2, settings)
	require.ErrorIs(t, err, service.ErrSubsiteNotApproved)
	bad := settings
	oldSupply := 0.9
	bad.Rates = []service.SubsiteRetail{{GroupID: 1, Retail: 1.5}, {GroupID: 2, Retail: 1, ExpectedSupply: &oldSupply}}
	_, err = s.UpdatePricing(ctx, 1, bad)
	require.ErrorIs(t, err, service.ErrSubsiteGroupInvalid, "a price increase to the requested retail rate must not silently remove the margin")
	bad.Rates = []service.SubsiteRetail{{GroupID: 1, Retail: 1.5}, {GroupID: 3, Retail: 2}}
	_, err = s.UpdateSettings(ctx, 1, bad)
	require.ErrorIs(t, err, service.ErrSubsiteGroupInvalid, "extra group cannot replace an authorized group")
	bad.Rates = []service.SubsiteRetail{{GroupID: 1, Retail: 1.5}, {GroupID: 2, Retail: 0.9999}}
	_, err = s.UpdateSettings(ctx, 1, bad)
	require.ErrorIs(t, err, service.ErrSubsiteBelowSupply)
	unchanged, err := s.ByUser(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, approved, unchanged, "one invalid price rolls back all prices and profile edits")
	saved, err := s.UpdateSettings(ctx, 1, settings)
	require.NoError(t, err)
	require.Equal(t, "新站名", saved.Name)
	require.True(t, saved.PricingConfirmed)
	store, err = s.SaveStore(ctx, 1, *store)
	require.NoError(t, err)
	require.True(t, store.Published)
	require.True(t, store.PricingConfirmed)
	public, err := s.ResolveStore(ctx, store.Host)
	require.NoError(t, err)
	require.Equal(t, in.LogoURL, public.LogoURL)
	access, err := s.ResolveStoreAccess(ctx, store.Host)
	require.NoError(t, err)
	require.Empty(t, access.LogoURL)
	require.Equal(t, public.ID, access.ID)
	require.Equal(t, 0.1234, saved.Rates[0].Supply)
	require.Equal(t, 1.5, saved.Rates[0].Retail)
	_, err = db.Exec(`UPDATE groups SET deleted_at=now() WHERE id=2`)
	require.NoError(t, err)
	_, err = s.UpdateSettings(ctx, 1, settings)
	require.ErrorIs(t, err, service.ErrSubsiteGroupInvalid)
	current, err := s.ByUser(ctx, 1)
	require.NoError(t, err)
	require.Len(t, current.Rates, 1)
}

func TestSubsiteInitialPricingAndRepublish(t *testing.T) {
	db := subsiteLegacyCustomerDB(t)
	_, err := db.Exec(`UPDATE subsites SET published=true WHERE id=1`)
	require.NoError(t, err)
	migrateSubsitePaymentModes(t, db)
	ctx := context.Background()
	s := service.NewSubsiteService(NewSubsiteRepository(db))
	legacy, err := s.ByUser(ctx, 1)
	require.NoError(t, err)
	require.True(t, legacy.PricingConfirmed)
	require.Nil(t, legacy.AgreementAcceptedAt)
	_, err = s.SaveStore(ctx, 2, service.StoreSettings{Published: true})
	require.ErrorIs(t, err, service.ErrSubsitePricingRequired)
	brand, err := s.UpdateBrand(ctx, 2, service.SubsiteSettings{Name: "Nova"})
	require.NoError(t, err)
	require.False(t, brand.PricingConfirmed)
	price := service.SubsiteSettings{Rates: []service.SubsiteRetail{{GroupID: 1, Retail: 1}}}
	confirmed, err := s.UpdatePricing(ctx, 2, price)
	require.NoError(t, err)
	require.True(t, confirmed.PricingConfirmed, "retail at cost is allowed when explicitly saved")
	_, err = db.Exec(`UPDATE groups SET status='inactive' WHERE id=1`)
	require.NoError(t, err)
	_, err = s.SaveStore(ctx, 2, service.StoreSettings{Published: true})
	require.ErrorIs(t, err, service.ErrSubsitePricingRequired, "cannot launch without an active pay-as-you-go group")
	_, err = db.Exec(`UPDATE groups SET status='active' WHERE id=1`)
	require.NoError(t, err)
	change := service.SubsiteOperationUpdate{Reason: "Adjust restrictions", Rates: []service.SubsiteSupply{{GroupID: 1, Supply: 1}}}
	result, err := s.UpdateOperations(ctx, 2, 42, change)
	require.NoError(t, err)
	store, err := s.SaveStore(ctx, 2, service.StoreSettings{Published: true})
	require.NoError(t, err)
	require.True(t, store.PricingConfirmed, "unrelated admin controls must preserve confirmation")
	change.Revision = result.Revision
	change.Rates[0].Supply = 1.5
	_, err = s.UpdateOperations(ctx, 2, 42, change)
	require.NoError(t, err)
	store, err = s.SaveStore(ctx, 2, service.StoreSettings{Published: true})
	require.NoError(t, err)
	require.True(t, store.Published)
	require.False(t, store.PricingConfirmed)
	_, err = s.SaveStore(ctx, 2, service.StoreSettings{Published: false})
	require.NoError(t, err)
	_, err = s.SaveStore(ctx, 2, service.StoreSettings{Published: true})
	require.ErrorIs(t, err, service.ErrSubsitePricingRequired)
}

func TestSubsitePaymentModeUpgrade(t *testing.T) {
	db := subsiteLegacyCustomerDB(t)
	_, err := db.Exec(`INSERT INTO users(id) VALUES (5),(6);
		INSERT INTO subsites(user_id,name,slug,contact,status) VALUES
			(3,'Vega','vega','contact','approved'),(4,'Nova','nova','contact','approved'),
			(5,'Atlas','atlas','contact','approved');
		UPDATE subsites SET payment_instructions='Bank transfer' WHERE id=1;
		UPDATE subsites SET payment_qr_url='https://example.test/qr' WHERE id=2;
		INSERT INTO subsite_payment_channels(site_id,provider,merchant_hint,encrypted_config,enabled)
			VALUES (3,'alipay','merchant','original',false);
		INSERT INTO subsite_customers(site_id,user_id,label,email,password_hash) VALUES (4,6,'Buyer','buyer@example.test','test');
		INSERT INTO subsite_plans(site_id,name,credit_usd,price_cny) VALUES(4,'Trial',1,10);
		INSERT INTO subsite_orders(site_id,customer_id,plan_id,plan_name,credit_usd,price_cny,reference)
			VALUES(4,1,1,'Trial',1,10,'previous');`)
	require.NoError(t, err)
	migrateSubsitePaymentModes(t, db)
	ctx := context.Background()
	s := service.NewSubsiteService(NewSubsiteRepository(db))
	sites, _, err := s.List(ctx)
	require.NoError(t, err)
	require.Len(t, sites, 5)
	require.Equal(t, "platform", sites[0].PaymentMode, "an unconfigured merchant adopts the default")
	for _, site := range sites[1:] {
		require.Equal(t, "independent", site.PaymentMode, site.Slug)
		require.Empty(t, site.PendingPaymentMode)
	}
	_, err = s.ReviewOrder(ctx, 4, 1, "approved", "")
	require.NoError(t, err, "an old transfer remains reviewable")
	view, err := s.Commerce(ctx, 4, 1)
	require.NoError(t, err)
	require.Len(t, view.Orders, 1)
	require.Equal(t, "independent", view.Orders[0].PaymentMode)
}

func TestSubsitePaymentLegacyCheckout(t *testing.T) {
	db := subsiteLegacyCustomerDB(t)
	_, err := db.Exec(`UPDATE subsites SET published=true WHERE id=1;
		INSERT INTO subsite_customers(site_id,user_id,label,email,password_hash) VALUES(1,3,'Buyer','buyer@example.test','test');
		INSERT INTO subsite_payment_channels(site_id,provider,merchant_hint,encrypted_config,enabled)
			VALUES (1,'alipay','merchant','original',false);
		INSERT INTO subsite_plans(site_id,name,credit_usd,price_cny,active) VALUES(1,'Legacy',2.75,10.10,false);
		INSERT INTO subsite_orders(site_id,customer_id,plan_id,plan_name,credit_usd,price_cny,reference,
			payment_channel_id,provider,payment_request_id,expires_at,pay_url)
			VALUES(1,1,1,'Legacy',2.75,10.10,'before',1,'alipay','request-original',now()+interval '1 hour','original-url');`)
	require.NoError(t, err)
	migrateSubsitePaymentModes(t, db)
	ctx := context.Background()
	r := NewSubsiteRepository(db).(service.SubsitePaymentRepository)
	saved, err := r.PaymentByRequest(ctx, 1, 1, "request-original")
	require.NoError(t, err)
	require.NotNil(t, saved)
	require.Equal(t, "original-url", saved.PayURL)
	require.Equal(t, "original", saved.Channel.EncryptedConfig)
	// A direct top-up retry must not replace the legacy order with a new
	// quote. The old channel remains valid even when it is now disabled.
	retry, err := r.CreatePaymentOrder(ctx, 1, 1, service.SubsiteRecharge{PriceCNY: "10.1", CreditUSD: "10.1"},
		"alipay", "request-original", "after", *saved.ExpiresAt, nil)
	require.NoError(t, err)
	require.Equal(t, saved.ID, retry.ID)
	require.Equal(t, "2.75", retry.CreditUSD.String())
	_, err = r.SettlePaymentOrder(ctx, saved.Channel.ID, saved.Reference, "legacy-paid", 1010)
	require.NoError(t, err)
	var correct bool
	require.NoError(t, db.QueryRow(`SELECT plan_id=1 AND plan_name='Legacy' AND status='approved' AND
		(SELECT balance=2.75 FROM users WHERE id=3) FROM subsite_orders WHERE id=$1`, saved.ID).Scan(&correct))
	require.True(t, correct)
}
