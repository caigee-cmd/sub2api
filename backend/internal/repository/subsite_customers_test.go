//go:build unit

package repository

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func subsiteCustomerDB(t *testing.T) *sql.DB {
	t.Helper()
	db := subsiteLegacyCustomerDB(t)
	migrateSubsitePaymentModes(t, db)
	return db
}

func migrateSubsitePaymentModes(t *testing.T, db *sql.DB) {
	t.Helper()
	var temporary bool
	require.NoError(t, db.QueryRow(`SELECT current_schema() LIKE 'pg_temp_%'`).Scan(&temporary))
	for _, name := range []string{
		"261_subsite_payment_mode.sql", "262_subsite_platform_funds.sql",
		"263_subsite_platform_capacity.sql", "264_subsite_balance_only.sql",
		"265_subsite_operations.sql", "266_subsite_finance.sql",
		"267_subsite_onboarding.sql",
	} {
		migration, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		// PostgreSQL only resolves functions in a temporary schema when
		// explicitly qualified, even with search_path set to pg_temp.
		query := string(migration)
		if temporary {
			query = strings.ReplaceAll(query, "FUNCTION record_subsite_daily_sale()", "FUNCTION pg_temp.record_subsite_daily_sale()")
		}
		_, err = db.Exec(query)
		require.NoError(t, err)
	}
}

func subsiteLegacyCustomerDB(t *testing.T) *sql.DB {
	t.Helper()
	db := subsiteTestConnection(t)
	_, err := db.Exec(`SET search_path = pg_temp`)
	require.NoError(t, err)
	createSubsiteTestTables(t, db)
	return db
}

func subsiteTestConnection(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("SUBSITE_TEST_DSN")
	if dsn == "" {
		t.Skip("Set SUBSITE_TEST_DSN to a disposable PostgreSQL database")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	// Keep the test's search_path for the lifetime of this connection.
	db.SetMaxOpenConns(1)
	return db
}

func createSubsiteTestTables(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`
		CREATE TABLE users (id bigint PRIMARY KEY, balance numeric(20,8) DEFAULT 0, updated_at timestamptz, status text DEFAULT 'active', restrict_public_groups boolean DEFAULT false, deleted_at timestamptz);
		CREATE TABLE groups (id bigint PRIMARY KEY, name text, status text DEFAULT 'active',
			subscription_type text DEFAULT 'standard', is_exclusive boolean DEFAULT false, deleted_at timestamptz);
		CREATE TABLE user_allowed_groups (user_id bigint, group_id bigint);
		CREATE TABLE api_keys (id bigserial PRIMARY KEY, user_id bigint, key text UNIQUE, name text,
			group_id bigint, status text DEFAULT 'active', deleted_at timestamptz, created_at timestamptz DEFAULT now(), updated_at timestamptz DEFAULT now());
		CREATE TABLE usage_logs (id bigserial PRIMARY KEY, user_id bigint, api_key_id bigint, model text, requested_model text,
			input_tokens int DEFAULT 0, output_tokens int DEFAULT 0, cache_creation_tokens int DEFAULT 0, cache_read_tokens int DEFAULT 0,
			actual_cost numeric, created_at timestamptz DEFAULT now());
		INSERT INTO users(id) VALUES (1),(2),(3),(4);
		INSERT INTO groups(id,name) VALUES (1,'Public'),(2,'Unlisted');`)
	require.NoError(t, err)
	for _, name := range []string{
		"255_subsites.sql", "256_subsite_customers.sql", "257_subsite_storefront.sql",
		"258_subsite_commerce.sql", "259_subsite_payments.sql", "260_subsite_receipt_claims.sql",
	} {
		migration, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		_, err = db.Exec(string(migration))
		require.NoError(t, err)
	}
	_, err = db.Exec(`INSERT INTO subsites(user_id,name,slug,contact,status) VALUES
		(1,'Orion','orion','contact','approved'),(2,'Lyra','lyra','contact','approved');
		INSERT INTO subsite_rates(site_id,group_id,supply,retail) SELECT id,1,1,1.2 FROM subsites;`)
	require.NoError(t, err)
}

func TestSubsiteCustomerInvites(t *testing.T) {
	db := subsiteCustomerDB(t)
	s := service.NewSubsiteService(NewSubsiteRepository(db))
	ctx := context.Background()
	_, _, err := s.IssueInvite(ctx, 3, "Customer")
	require.ErrorIs(t, err, service.ErrSubsiteNotApproved)
	token, _, err := s.IssueInvite(ctx, 1, "  First Customer  ")
	require.NoError(t, err)
	previewName, slug, err := s.PreviewInvite(ctx, 3, token)
	require.NoError(t, err)
	require.Equal(t, "Orion", previewName)
	require.Equal(t, "orion", slug)
	_, _, err = s.Join(ctx, 1, token)
	require.ErrorIs(t, err, service.ErrSubsiteInvite, "the owner cannot redeem a customer's invite")
	id, name, err := s.Join(ctx, 3, token)
	require.NoError(t, err)
	require.Equal(t, "Orion", name)
	_, _, err = s.PreviewInvite(ctx, 4, token)
	require.ErrorIs(t, err, service.ErrSubsiteInvite)
	_, _, err = s.Join(ctx, 4, token)
	require.ErrorIs(t, err, service.ErrSubsiteInvite, "an invite can be redeemed only once")
	require.ErrorIs(t, s.SetCustomerStatus(ctx, 2, id, "paused"), service.ErrSubsiteCustomer)
	require.NoError(t, s.SetCustomerStatus(ctx, 1, id, "paused"))
	second, _, err := s.IssueInvite(ctx, 1, "New Customer")
	require.NoError(t, err)
	_, _, err = s.Join(ctx, 3, second)
	require.ErrorIs(t, err, service.ErrSubsiteMemberExists)
	page, err := s.Customers(ctx, 1, service.SubsiteReportQuery{Page: 1, PageSize: 20, Days: 7, Search: "first"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "First Customer", page.Items[0].Label)
	require.Equal(t, "paused", page.Items[0].Status, "rejoining cannot bypass a pause")
	require.Nil(t, page.Items[0].LastUsedAt)
	_, err = s.SetCustomerLabel(ctx, 2, id, "Foreign owner")
	require.ErrorIs(t, err, service.ErrSubsiteCustomer)
	label, err := s.SetCustomerLabel(ctx, 1, id, "  Team A  ")
	require.NoError(t, err)
	require.Equal(t, "Team A", label)
	page, err = s.Customers(ctx, 1, service.SubsiteReportQuery{Page: 1, PageSize: 20, Days: 7, Search: "Team A"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "paused", page.Items[0].Status)
	res, err := db.Exec(`UPDATE subsite_invites SET expires_at=now()-interval '1 second'`)
	require.NoError(t, err)
	remaining, err := res.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), remaining, "a duplicate signup must not consume the invite")
	_, _, err = s.Join(ctx, 4, second)
	require.ErrorIs(t, err, service.ErrSubsiteInvite)
}

func TestSubsiteCustomerUsageScope(t *testing.T) {
	db := subsiteCustomerDB(t)
	ctx := context.Background()
	s := service.NewSubsiteService(NewSubsiteRepository(db))
	// User 3 belongs to both sites; user 4 is another customer of the first site.
	_, err := db.Exec(`INSERT INTO subsite_customers(id,site_id,user_id,label) VALUES
		(11,1,3,'Private note'), (12,1,4,'Other customer'), (21,2,3,'Other site');
		INSERT INTO api_keys(id,user_id,key,group_id) VALUES (1,3,'personal',1), (2,3,'orion',1), (3,3,'lyra',1), (4,4,'second',1);
		INSERT INTO subsite_customer_keys(api_key_id,customer_id,group_id,created_at) VALUES
		(2,11,1,now()-interval '20 days'),(3,21,1,now()),(4,12,1,now());
		INSERT INTO usage_logs(user_id,api_key_id,model,requested_model,input_tokens,output_tokens,cache_creation_tokens,cache_read_tokens,actual_cost,created_at) VALUES
		(3,1,'personal',NULL,100,0,0,0,100,now()),
		(3,3,'other-site',NULL,100,0,0,0,100,now()),
		(4,2,'wrong-account',NULL,100,0,0,0,100,now()),
		(3,2,'before-binding',NULL,100,0,0,0,100,now()-interval '21 days'),
		(3,2,'older',NULL,10,0,0,0,1,now()-interval '10 days'),
		(3,2,'upstream','requested',12,3,4,5,0.25,now()),
		(4,4,'another',NULL,2,1,0,0,0.50,now());`)
	require.NoError(t, err)
	q := service.SubsiteReportQuery{Days: 7, Page: 1, PageSize: 1}
	owner, err := s.OwnerUsage(ctx, 1, q)
	require.NoError(t, err)
	require.Equal(t, int64(2), owner.Total)
	require.Equal(t, service.SubsiteUsageSummary{Requests: 2, Tokens: 27, ActualCost: 0.75}, owner.Summary)
	require.Len(t, owner.Items, 1)
	require.Equal(t, "Other customer", owner.Items[0].CustomerLabel)
	q.Page = 2
	page, err := s.Customers(ctx, 1, q)
	require.NoError(t, err)
	require.Equal(t, int64(2), page.Total)
	require.Len(t, page.Items, 1)
	current := service.SubsiteUsageSummary{Requests: 1, Tokens: 24, ActualCost: 0.25}
	require.Equal(t, current, page.Items[0].SubsiteUsageSummary)
	require.Equal(t, int64(1), page.Items[0].KeyCount)
	require.NotNil(t, page.Items[0].LastUsedAt)
	q.Page, q.CustomerID = 1, 11
	owner, err = s.OwnerUsage(ctx, 1, q)
	require.NoError(t, err)
	require.Equal(t, current, owner.Summary)
	require.Equal(t, "Private note", owner.CustomerLabel)
	require.Len(t, owner.Items, 1)
	require.Equal(t, "requested", owner.Items[0].Model)
	require.Equal(t, int64(9), owner.Items[0].CacheTokens)
	_, err = s.OwnerUsage(ctx, 2, q)
	require.ErrorIs(t, err, service.ErrSubsiteCustomer)
	_, err = s.MemberUsage(ctx, 4, 11, q)
	require.ErrorIs(t, err, service.ErrSubsiteCustomer)
	q.CustomerID = 12 // A customer-supplied filter must never grant access to a peer.
	member, err := s.MemberUsage(ctx, 3, 11, q)
	require.NoError(t, err)
	require.Equal(t, current, member.Summary)
	require.Empty(t, member.CustomerLabel)
	require.Len(t, member.Items, 1)
	require.Empty(t, member.Items[0].CustomerLabel)
	_, err = db.Exec(`UPDATE api_keys SET deleted_at=now() WHERE id=2`)
	require.NoError(t, err)
	q.Days, q.Search = 30, "Private"
	page, err = s.Customers(ctx, 1, q)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Zero(t, page.Items[0].KeyCount)
	require.Equal(t, service.SubsiteUsageSummary{Requests: 2, Tokens: 34, ActualCost: 1.25}, page.Items[0].SubsiteUsageSummary,
		"soft-deleting a key must preserve attributable history but never include calls before binding")
}

func TestSubsiteCustomerKeyLifecycle(t *testing.T) {
	db := subsiteCustomerDB(t)
	ctx := context.Background()
	repo := NewSubsiteRepository(db)
	_, err := db.Exec(`INSERT INTO subsite_customers(id,site_id,user_id,label) VALUES (11,1,3,'Orion customer'), (21,2,3,'Lyra customer')`)
	require.NoError(t, err)
	_, _, err = repo.CreateCustomerKey(ctx, 4, 11, 1, "wrong-user")
	require.ErrorIs(t, err, service.ErrSubsiteAccess)
	_, _, err = repo.CreateCustomerKey(ctx, 3, 11, 2, "unlisted-group")
	require.ErrorIs(t, err, service.ErrSubsiteAccess)
	first, name, err := repo.CreateCustomerKey(ctx, 3, 11, 1, "orion")
	require.NoError(t, err)
	require.NotEmpty(t, name)
	second, _, err := repo.CreateCustomerKey(ctx, 3, 21, 1, "lyra")
	require.NoError(t, err)
	checkActive := func(keyID int64, expected bool) {
		t.Helper()
		site, active, err := repo.CustomerKeyAccess(ctx, keyID, 3, 1)
		require.Nil(t, site, "legacy invitations retain main-site billing")
		require.NoError(t, err)
		require.Equal(t, expected, active)
	}
	checkActive(first, true)
	require.NoError(t, repo.SetCustomerStatus(ctx, 1, 11, "paused"))
	checkActive(first, false)
	checkActive(second, true)
	_, _, err = repo.CreateCustomerKey(ctx, 3, 11, 1, "paused")
	require.ErrorIs(t, err, service.ErrSubsiteAccess)
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&count))
	require.Equal(t, 2, count, "refused requests must not leave unbound keys")
	memberships, err := repo.Memberships(ctx, 3)
	require.NoError(t, err)
	require.Len(t, memberships, 2)
	require.Equal(t, "Lyra", memberships[0].SiteName)
	require.Equal(t, []service.SubsiteGroup{{ID: 1, Name: "Public"}}, memberships[0].Groups)
	require.Equal(t, "paused", memberships[1].Status)
	require.Empty(t, memberships[1].Groups)
	require.Equal(t, int64(1), memberships[1].KeyCount)
	require.NoError(t, repo.SetCustomerStatus(ctx, 1, 11, "active"))
	checkActive(first, true)
	_, err = db.Exec(`UPDATE users SET restrict_public_groups=true WHERE id=3`)
	require.NoError(t, err)
	checkActive(first, false)
	_, err = db.Exec(`INSERT INTO user_allowed_groups(user_id,group_id) VALUES (3,1)`)
	require.NoError(t, err)
	checkActive(first, true)
	_, err = db.Exec(`DELETE FROM subsite_rates WHERE site_id=1`)
	require.NoError(t, err)
	checkActive(first, false)
	checkActive(second, true)
	_, err = db.Exec(`UPDATE api_keys SET deleted_at=now() WHERE key='lyra'`)
	require.NoError(t, err)
	checkActive(second, false)
}
