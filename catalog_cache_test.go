package shop2topup_test

// The kept catalogue lists (SDK_CONTRACT.md §10.21): the API allows 2 calls a minute per list.

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

// catalogServer answers the three lists like the API; fail may answer instead.
type catalogServer struct {
	mu    sync.Mutex
	urls  []string
	fail  responder
	price float64
}

func (s *catalogServer) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.urls = append(s.urls, req.URL.String()[len(testBase):])
	fail, price := s.fail, s.price
	s.mu.Unlock()
	if fail != nil {
		return fail(&call{}, req)
	}
	data := map[string][]any{
		"/endpoints/v1/catalog/big-categories": {
			map[string]any{"id": 1, "name": "Mobile", "image_url": "https://img/1.webp"}, map[string]any{"id": 2, "name": "Cards"},
		},
		"/endpoints/v1/catalog/categories": {
			map[string]any{"id": 10, "name": "Free Fire", "big_category_id": 1, "big_category_name": "Mobile", "image_url": "https://img/10.webp"},
			map[string]any{"id": 20, "name": "Steam", "big_category_id": 2, "big_category_name": "Cards"},
		},
		"/endpoints/v1/catalog/subcategories": {
			map[string]any{"item_id": 100, "name": "100 Diamonds", "category_id": 10, "price": price, "in_stock": true, "product_type": "topup"},
			map[string]any{"item_id": 200, "name": "Steam 10", "category_id": 20, "price": 10, "in_stock": true, "product_type": "voucher"},
		},
	}[req.URL.Path]
	return jsonR(200, map[string]any{"success": true, "data": data})(&call{}, req)
}

func (s *catalogServer) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.urls...)
}

func (s *catalogServer) set(fail responder, price float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail, s.price = fail, price
}

func catalogClient(t *testing.T, clk *fakeClock, opts ...shop2topup.Option) (*shop2topup.Client, *catalogServer) {
	t.Helper()
	s := &catalogServer{price: 0.95}
	return newClient(t, nil, clk, append([]shop2topup.Option{shop2topup.WithHTTPClient(&http.Client{Transport: s})}, opts...)...), s
}

func packIDs(t *testing.T, packs []shop2topup.Pack, err error) []int64 {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	out := []int64{}
	for _, p := range packs {
		out = append(out, p.ID)
	}
	return out
}

func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func TestCatalogCacheTenSearchesLoadEachListOnce(t *testing.T) {
	c, s := catalogClient(t, nil)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if packs, err := c.Catalog.Find(ctx, "diamonds", nil); err != nil || len(packs) != 1 || packs[0].ID != 100 {
				t.Errorf("find: %v %v", packs, err)
			}
		}()
	}
	wg.Wait()
	for i := 0; i < 5; i++ {
		packs, err := c.Catalog.Find(ctx, "steam", nil)
		eq(t, packIDs(t, packs, err)[0], int64(200), "steam")
	}
	got := s.calls()
	sort.Strings(got)
	if want := []string{"/catalog/big-categories?for_ui=true", "/catalog/categories?for_ui=true", "/catalog/subcategories"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls: %v", got)
	}
}

func TestCatalogCacheCategoryAfterCategoryIsOneCall(t *testing.T) {
	c, s := catalogClient(t, nil)
	for id, want := range map[int64][]int64{10: {100}, 20: {200}, 999: {}, 0: {100, 200}} {
		packs, err := c.Catalog.Packs(ctx, &shop2topup.PacksParams{CategoryID: id})
		if got := packIDs(t, packs, err); !reflect.DeepEqual(got, want) {
			t.Fatalf("category %d: %v", id, got)
		}
	}
	eq(t, len(s.calls()), 1, "calls")
	cats, err := c.Catalog.Categories(ctx, &shop2topup.CategoriesParams{GameID: 1})
	if err != nil || len(cats) != 1 || cats[0].ID != 10 || cats[0].ImageURL != "" {
		t.Fatalf("categories: %+v %v", cats, err)
	}
	cats, _ = c.Catalog.Categories(ctx, &shop2topup.CategoriesParams{GameID: 1, WithImages: true})
	eq(t, cats[0].ImageURL, "https://img/10.webp", "image on request")
	eq(t, len(s.calls()), 2, "calls")
}

func TestCatalogCacheReloadsAfterFiveMinutes(t *testing.T) {
	clk := newClock()
	c, s := catalogClient(t, clk)
	_, _ = c.Catalog.Packs(ctx, nil)
	clk.advance(299 * time.Second)
	_, _ = c.Catalog.Packs(ctx, nil)
	eq(t, len(s.calls()), 1, "still kept")
	s.set(nil, 1.5)
	clk.advance(2 * time.Second)
	packs, err := c.Catalog.Packs(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, packs[0].Price, shop2topup.Money("1.500000"), "new price")
	eq(t, len(s.calls()), 2, "calls")
}

func TestCatalogCacheFailedReloadServesTheOldList(t *testing.T) {
	for name, down := range map[string]responder{
		"busy":    jsonR(429, errBody("RATE_LIMIT_EXCEEDED", map[string]any{"retryable": true, "retry_after": 45})),
		"network": func(*call, *http.Request) (*http.Response, error) { return nil, errors.New("socket hang up") },
		"500":     jsonR(500, errBody("INTERNAL_ERROR", nil)),
	} {
		t.Run(name, func(t *testing.T) {
			clk := newClock()
			c, s := catalogClient(t, clk)
			_, _ = c.Catalog.Packs(ctx, nil)
			s.set(down, 0)
			clk.advance(301 * time.Second)
			for i := 0; i < 2; i++ {
				packs, err := c.Catalog.Packs(ctx, nil)
				eq(t, len(packIDs(t, packs, err)), 2, "old list")
			}
			eq(t, len(s.calls()), 2, "one attempt, then quiet for a minute")
			eq(t, len(clk.Sleeps()), 0, "nobody waits")
			clk.advance(61 * time.Second)
			_, _ = c.Catalog.Packs(ctx, nil)
			eq(t, len(s.calls()), 3, "tried again")
			clk.advance(time.Hour)
			if _, err := c.Catalog.Packs(ctx, nil); err == nil {
				t.Fatal("after an hour the error must show")
			}
		})
	}
}

func TestCatalogCacheRefusedKeyIsNotHidden(t *testing.T) {
	clk := newClock()
	c, s := catalogClient(t, clk)
	_, _ = c.Catalog.Packs(ctx, nil)
	s.set(jsonR(401, errBody("INVALID_API_KEY", nil)), 0)
	clk.advance(301 * time.Second)
	for i := 0; i < 2; i++ {
		_, err := c.Catalog.Packs(ctx, nil)
		wantCode(t, err, shop2topup.CodeInvalidAPIKey)
	}
}

func TestCatalogCacheOffAndCancelledCaller(t *testing.T) {
	c, s := catalogClient(t, nil, shop2topup.WithCatalogCache(0))
	_, _ = c.Catalog.Packs(ctx, &shop2topup.PacksParams{CategoryID: 10})
	_, _ = c.Catalog.Packs(ctx, &shop2topup.PacksParams{CategoryID: 10})
	if got := s.calls(); !reflect.DeepEqual(got, []string{"/catalog/subcategories?categoryId=10", "/catalog/subcategories?categoryId=10"}) {
		t.Fatalf("calls: %v", got)
	}
	if shop2topup.New(testKey, shop2topup.WithCatalogCache(-1)).Err() == nil {
		t.Fatal("a negative duration must be refused")
	}

	// A caller that gives up must not fail the next one.
	c, _ = catalogClient(t, nil)
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Catalog.Packs(gone, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	packs, err := c.Catalog.Packs(ctx, nil)
	eq(t, len(packIDs(t, packs, err)), 2, "next caller")
	packs[0].Raw[0] = 'X'
	again, err := c.Catalog.Packs(ctx, nil)
	eq(t, len(packIDs(t, again, err)), 2, "list")
	eq(t, again[0].Raw[0], byte('{'), "changing a returned Raw does not change the kept list")
}
