//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSubsiteApplicationValidation(t *testing.T) {
	s := NewSubsiteService(nil)
	ctx := context.Background()
	t.Setenv("SUBSITE_ROOT_DOMAIN", "shops.example.test")
	t.Setenv("SUBSITE_PRIMARY_HOSTS", "customer.example.test, Existing.shops.example.test:443,portal.shops.example.test.")
	t.Setenv("SUBSITE_RESERVED_SLUGS", "devops,  EDGE  ,public-site")
	for _, slug := range []string{"api", "admin", "xn--forbidden", "example.com", "-abc", "abc-", "ab", "Foo", strings.Repeat("a", 33), "existing", "portal", "devops", "edge", "public-site"} {
		_, err := s.Apply(ctx, 1, SubsiteApplication{Name: "示例站", Contact: "example", Slug: slug})
		require.ErrorIs(t, err, ErrSubsiteSlugInvalid, slug)
	}
	require.Empty(t, StorefrontSlug("Edge.shops.example.test"))
	require.Empty(t, StorefrontSlug("existing.shops.example.test"))
	require.Equal(t, "customer", StorefrontSlug("customer.shops.example.test"))
	_, err := s.Apply(ctx, 1, SubsiteApplication{Name: strings.Repeat("站", 33), Contact: "example", Slug: "example"})
	require.ErrorIs(t, err, ErrSubsiteInvalid)
	in := SubsiteApplication{Name: "示例站", Contact: "example", Slug: "example"}
	for _, version := range []string{"", "v0", "future"} {
		in.AgreementVersion = version
		_, err = s.Apply(ctx, 1, in)
		require.ErrorIs(t, err, ErrSubsiteAgreementRequired)
	}
	in.AgreementVersion, in.PaymentMode = SubsiteAgreementVersion, "unknown"
	_, err = s.Apply(ctx, 1, in)
	require.ErrorIs(t, err, ErrSubsiteInvalid)
}

func TestSubsiteLogoValidation(t *testing.T) {
	picture := func(w, h int) []byte {
		t.Helper()
		var buf bytes.Buffer
		require.NoError(t, png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, w, h))))
		return buf.Bytes()
	}
	inline := func(data []byte) string { return subsitePNGPrefix + base64.StdEncoding.EncodeToString(data) }
	img := picture(256, 256)
	safe, err := normalizeSubsiteLogo(inline(append(img, []byte("trailing data")...)))
	require.NoError(t, err)
	require.Equal(t, inline(img), safe)
	remote, err := normalizeSubsiteLogo(" https://example.test/icon.png ")
	require.NoError(t, err)
	require.Equal(t, "https://example.test/icon.png", remote)
	s := NewSubsiteService(nil)
	ctx := context.Background()
	for _, bad := range []string{"http://example.test/logo.png", "https://user@example.test/logo.png",
		"data:image/svg+xml;base64,QQ==", subsitePNGPrefix + "invalid", inline(img[:32]),
		inline(picture(257, 1)), inline(picture(1, 257)), inline(append(img, make([]byte, maxSubsitePNG)...))} {
		_, err = s.Apply(ctx, 1, SubsiteApplication{Name: "Demo", Contact: "example", Slug: "example", AgreementVersion: SubsiteAgreementVersion, LogoURL: bad})
		require.ErrorIs(t, err, ErrSubsiteLogoInvalid)
		_, err = s.SaveStore(ctx, 1, StoreSettings{LogoURL: bad})
		require.ErrorIs(t, err, ErrSubsiteLogoInvalid)
	}
	_, err = s.SaveStore(ctx, 1, StoreSettings{PaymentQRURL: safe})
	require.ErrorIs(t, err, ErrSubsiteInvalid, "payment QR URLs remain HTTPS-only")
}

func TestSubsitePricingValidation(t *testing.T) {
	s := NewSubsiteService(nil)
	ctx := context.Background()
	for _, bad := range []float64{math.NaN(), math.Inf(1), -1, 0, 0.00001, 0.12345, 100.01} {
		_, err := s.Review(ctx, 1, SubsiteReview{Decision: SubsiteApproved, Rates: []SubsiteSupply{{GroupID: 1, Supply: bad}}})
		require.ErrorIs(t, err, ErrSubsiteRateInvalid)
		_, err = s.UpdateSettings(ctx, 1, SubsiteSettings{Name: "示例站", Rates: []SubsiteRetail{{GroupID: 1, Retail: bad}}})
		require.ErrorIs(t, err, ErrSubsiteRateInvalid)
	}
	for _, review := range []SubsiteReview{{Decision: "pending"}, {Decision: SubsiteRejected, Reason: " "}, {Decision: SubsiteRejected, Reason: "退回", Rates: []SubsiteSupply{{GroupID: 1, Supply: 1}}}} {
		_, err := s.Review(ctx, 1, review)
		require.ErrorIs(t, err, ErrSubsiteInvalid)
	}
	_, err := s.Review(ctx, 1, SubsiteReview{Decision: SubsiteApproved})
	require.ErrorIs(t, err, ErrSubsiteGroupInvalid)
	_, err = s.UpdateSettings(ctx, 1, SubsiteSettings{Name: "示例站", Rates: []SubsiteRetail{{GroupID: 1, Retail: 1}, {GroupID: 1, Retail: 2}}})
	require.ErrorIs(t, err, ErrSubsiteGroupInvalid)
}

type subsiteWriteRecorder struct {
	SubsiteRepository
	writes []SubsiteSettings
}

func (r *subsiteWriteRecorder) UpdateSettings(_ context.Context, _ int64, in SubsiteSettings) (*Subsite, error) {
	r.writes = append(r.writes, in)
	return &Subsite{}, nil
}

func TestSubsiteScopedEdits(t *testing.T) {
	ctx := context.Background()
	repo := &subsiteWriteRecorder{}
	svc := NewSubsiteService(repo)
	if _, err := svc.UpdateBrand(ctx, 1, SubsiteSettings{Name: "  Orion  ", Rates: []SubsiteRetail{{GroupID: 1, Retail: 0}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdatePricing(ctx, 1, SubsiteSettings{Name: "stale", Support: "old", Rates: []SubsiteRetail{{GroupID: 1, Retail: 1.2}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateBrand(ctx, 1, SubsiteSettings{Name: " "}); err != ErrSubsiteInvalid {
		t.Fatal("unexpected blank name result", err)
	}
	if _, err := svc.UpdatePricing(ctx, 1, SubsiteSettings{}); err != ErrSubsiteGroupInvalid {
		t.Fatal("unexpected missing groups result", err)
	}
	if _, err := svc.UpdatePricing(ctx, 1, SubsiteSettings{Rates: []SubsiteRetail{{GroupID: 1, Retail: 1.00001}}}); err != ErrSubsiteRateInvalid {
		t.Fatal("unexpected bad rate result", err)
	}
	if len(repo.writes) != 2 {
		t.Fatal("unexpected write count", len(repo.writes))
	}
	brand, prices := repo.writes[0], repo.writes[1]
	if brand.Name != "Orion" || brand.Rates != nil || !brand.UpdatesBrand() || brand.UpdatesPricing() {
		t.Fatal("brand edit also changed pricing")
	}
	if prices.Name != "" || prices.Support != "" || prices.UpdatesBrand() || !prices.UpdatesPricing() || len(prices.Rates) != 1 {
		t.Fatal("pricing edit also changed brand")
	}
}
