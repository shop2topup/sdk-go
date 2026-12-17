package shop2topup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// AccountService is c.Account.
type AccountService struct {
	c   *core
	err error
}

// Get returns the account email and wallet balance.
func (s *AccountService) Get(ctx context.Context) (*Account, error) {
	if s.err != nil {
		return nil, s.err
	}
	body, raw, err := s.c.do(ctx, request{method: http.MethodGet, path: "/account"})
	if err != nil {
		return nil, err
	}
	o, ok := asObject(body["account"])
	if !ok {
		return nil, s.c.shapeError(raw, "no `account` object")
	}
	// §10.18: a missing or non-money wallet is UNEXPECTED_RESPONSE, never a made-up zero.
	if moneyFromJSON(o["wallet"]) == "" {
		return nil, s.c.shapeError(raw, "no money value at `account.wallet`")
	}
	return toAccount(body["account"], o), nil
}

// CatalogService is c.Catalog: games → categories → packs, prices, per-game fields.
//
// The API allows 2 calls a minute for each of the three lists. So Games, Categories, Packs and
// Find load a whole list once, keep it for 5 minutes (WithCatalogCache) and filter it on your
// side. Price and Fields are always live.
type CatalogService struct {
	c   *core
	err error
}

// CatalogOptions filters Catalog.Games. nil = defaults.
type CatalogOptions struct {
	// Locale is the language of Description (en, fr, es, ru, ar, tr, fa...).
	Locale string
	// WithImages fills ImageURL.
	WithImages bool
}

// CategoriesParams filters Catalog.Categories. nil = every category.
type CategoriesParams struct {
	// GameID keeps the categories of one game (0 = all).
	GameID int64
	// Locale has no effect on categories today (sent as given).
	Locale string
	// WithImages fills ImageURL.
	WithImages bool
}

// PacksParams filters Catalog.Packs. nil = every pack.
type PacksParams struct {
	// CategoryID keeps the packs of one category (0 = all).
	CategoryID int64
	// Locale and WithImages have no effect on packs today (sent as given).
	Locale     string
	WithImages bool
}

// FindOptions filters Catalog.Find. nil = every type.
type FindOptions struct {
	// Type keeps only PackTypeTopup or only PackTypeVoucher packs ("" = both).
	Type string
}

func catalogQuery(locale string, withImages bool) url.Values {
	q := url.Values{}
	if locale != "" {
		q.Set("locale", locale)
	}
	if withImages {
		q.Set("for_ui", "true")
	}
	return q
}

// item is one object of a `data` array: its raw bytes and its keys.
type item struct {
	raw json.RawMessage
	obj object
}

// canFilter: an id the server refuses (negative, over nine digits) is sent to it, so its error
// stays the same.
func canFilter(id int64) bool { return id >= 0 && id <= 999_999_999 }

// whole gives one whole list from the cache. Only called when s.c.lists is set.
func (s *CatalogService) whole(ctx context.Context, path string, q url.Values) (*keptList, error) {
	return s.c.lists.get(ctx, path+"?"+q.Encode(), s.c.clock, func(once bool) (*keptList, error) {
		body, items, err := s.request(ctx, request{method: http.MethodGet, path: path, query: q, once: once})
		if err != nil {
			return nil, err
		}
		return &keptList{body: body, items: items}, nil
	})
}

func (s *CatalogService) list(ctx context.Context, path string, q url.Values) (object, []item, error) {
	return s.request(ctx, request{method: http.MethodGet, path: path, query: q})
}

func (s *CatalogService) request(ctx context.Context, r request) (object, []item, error) {
	body, raw, err := s.c.do(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	arr, ok := asArray(body["data"])
	if !ok {
		return nil, nil, s.c.shapeError(raw, "no `data` array")
	}
	var items []item
	for _, r := range arr {
		if o, ok := asObject(r); ok {
			items = append(items, item{raw: r, obj: o})
		}
	}
	return body, items, nil
}

// Games lists every game (API: big category).
func (s *CatalogService) Games(ctx context.Context, opts *CatalogOptions) ([]Game, error) {
	if s.err != nil {
		return nil, s.err
	}
	if opts == nil {
		opts = &CatalogOptions{}
	}
	const path = "/catalog/big-categories"
	if s.c.lists != nil {
		kept, err := s.whole(ctx, path, catalogQuery(opts.Locale, true))
		if err != nil {
			return nil, err
		}
		out := make([]Game, 0, len(kept.items))
		for _, it := range kept.items {
			g := toGame(it.raw, it.obj)
			if !opts.WithImages {
				g.ImageURL = ""
			}
			out = append(out, g)
		}
		return out, nil
	}
	_, items, err := s.list(ctx, path, catalogQuery(opts.Locale, opts.WithImages))
	if err != nil {
		return nil, err
	}
	out := make([]Game, 0, len(items))
	for _, it := range items {
		out = append(out, toGame(it.raw, it.obj))
	}
	return out, nil
}

// Categories lists categories, optionally of one game.
func (s *CatalogService) Categories(ctx context.Context, p *CategoriesParams) ([]Category, error) {
	if s.err != nil {
		return nil, s.err
	}
	if p == nil {
		p = &CategoriesParams{}
	}
	const path = "/catalog/categories"
	if s.c.lists != nil && canFilter(p.GameID) {
		kept, err := s.whole(ctx, path, catalogQuery("", true))
		if err != nil {
			return nil, err
		}
		out := []Category{}
		for _, it := range kept.items {
			if p.GameID != 0 && intOr(it.obj["big_category_id"], 0) != p.GameID {
				continue
			}
			c := toCategory(it.raw, it.obj)
			if !p.WithImages {
				c.ImageURL = ""
			}
			out = append(out, c)
		}
		return out, nil
	}
	q := catalogQuery(p.Locale, p.WithImages)
	if p.GameID != 0 {
		q.Set("bigCategoryId", strconv.FormatInt(p.GameID, 10))
	}
	_, items, err := s.list(ctx, path, q)
	if err != nil {
		return nil, err
	}
	out := make([]Category, 0, len(items))
	for _, it := range items {
		out = append(out, toCategory(it.raw, it.obj))
	}
	return out, nil
}

// Packs lists packs, optionally of one category. Pack.Price is the list price formatted to
// six decimals ("" when PricesLocked); Catalog.Price is the exact one to show and to pass as
// ExpectedPrice.
func (s *CatalogService) Packs(ctx context.Context, p *PacksParams) ([]Pack, error) {
	if s.err != nil {
		return nil, s.err
	}
	if p == nil {
		p = &PacksParams{}
	}
	const path = "/catalog/subcategories"
	if s.c.lists != nil && canFilter(p.CategoryID) {
		kept, err := s.whole(ctx, path, url.Values{})
		if err != nil {
			return nil, err
		}
		locked, _ := asBool(kept.body["prices_locked"])
		out := []Pack{}
		for _, it := range kept.items {
			if p.CategoryID != 0 && intOr(it.obj["category_id"], 0) != p.CategoryID {
				continue
			}
			out = append(out, toPack(it.raw, it.obj, locked))
		}
		return out, nil
	}
	q := catalogQuery(p.Locale, p.WithImages)
	if p.CategoryID != 0 {
		q.Set("categoryId", strconv.FormatInt(p.CategoryID, 10))
	}
	body, items, err := s.list(ctx, path, q)
	if err != nil {
		return nil, err
	}
	locked, _ := asBool(body["prices_locked"])
	out := make([]Pack, 0, len(items))
	for _, it := range items {
		out = append(out, toPack(it.raw, it.obj, locked))
	}
	return out, nil
}

// Price returns the exact price of one pack for your account. Returns CodeReloadRequired
// when the account's prices are locked.
func (s *CatalogService) Price(ctx context.Context, packID int64) (*PackPrice, error) {
	if s.err != nil {
		return nil, s.err
	}
	body, raw, err := s.c.do(ctx, request{method: http.MethodGet, path: "/catalog/subcategory/" + strconv.FormatInt(packID, 10) + "/price"})
	if err != nil {
		return nil, err
	}
	if o, ok := asObject(body["data"]); ok {
		if p := toPackPrice(body["data"], o); p != nil {
			return p, nil
		}
	}
	return nil, s.c.shapeError(raw, "no `data.unit_price`")
}

// Fields returns the inputs a category needs (player id, zone, server...). Build your form
// from them. A category that needs no input (every gift-card category) gives an empty slice:
// the server answers NO_REQUIREMENTS_FOUND for it, which Fields turns into "no fields".
func (s *CatalogService) Fields(ctx context.Context, categoryID int64) ([]Field, error) {
	if s.err != nil {
		return nil, s.err
	}
	_, items, err := s.list(ctx, "/catalog/category/"+strconv.FormatInt(categoryID, 10)+"/requirements", nil)
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Code == CodeNoRequirementsFound {
			return []Field{}, nil
		}
		return nil, err
	}
	out := make([]Field, 0, len(items))
	for _, it := range items {
		out = append(out, toField(it.raw, it.obj))
	}
	return out, nil
}

// Find returns the packs whose own name, category name or game name contains text (case- and
// accent-insensitive for Latin letters). It searches the kept lists: no API call while they are fresh.
func (s *CatalogService) Find(ctx context.Context, text string, opts *FindOptions) ([]Pack, error) {
	if s.err != nil {
		return nil, s.err
	}
	games, err := s.Games(ctx, nil)
	if err != nil {
		return nil, err
	}
	cats, err := s.Categories(ctx, nil)
	if err != nil {
		return nil, err
	}
	packs, err := s.Packs(ctx, nil)
	if err != nil {
		return nil, err
	}
	needle := fold(text)
	gameName := map[int64]string{}
	for _, g := range games {
		gameName[g.ID] = g.Name
	}
	catText := map[int64][]string{}
	for _, c := range cats {
		gn := c.GameName
		if gn == "" {
			gn = gameName[c.GameID]
		}
		catText[c.ID] = []string{c.Name, gn}
	}
	out := []Pack{}
	for _, p := range packs {
		if opts != nil && opts.Type != "" && p.Type != opts.Type {
			continue
		}
		if needle == "" {
			out = append(out, p)
			continue
		}
		hay := append([]string{p.Name, p.CategoryName}, catText[p.CategoryID]...)
		for _, h := range hay {
			if h != "" && strings.Contains(fold(h), needle) {
				out = append(out, p)
				break
			}
		}
	}
	return out, nil
}

// accents maps common precomposed Latin letters to their base letter (no x/text needed).
var accents = func() map[rune]rune {
	pairs := []string{
		"ÀÁÂÃÄÅĀĂĄàáâãäåāăą", "aaaaaaaaaaaaaaaaaaa",
		"ÇĆĈĊČçćĉċč", "cccccccccc",
		"ĎĐďđ", "dddd",
		"ÈÉÊËĒĔĖĘĚèéêëēĕėęě", "eeeeeeeeeeeeeeeeee",
		"ĜĞĠĢĝğġģ", "gggggggg",
		"ĤĦĥħ", "hhhh",
		"ÌÍÎÏĨĪĬĮİìíîïĩīĭįı", "iiiiiiiiiiiiiiiiii",
		"Ĵĵ", "jj",
		"Ķķ", "kk",
		"ĹĻĽĿŁĺļľŀł", "llllllllll",
		"ÑŃŅŇñńņň", "nnnnnnnn",
		"ÒÓÔÕÖØŌŎŐòóôõöøōŏő", "oooooooooooooooooo",
		"ŔŖŘŕŗř", "rrrrrr",
		"ŚŜŞŠśŝşšȘș", "ssssssssss",
		"ŢŤŦţťŧȚț", "tttttttt",
		"ÙÚÛÜŨŪŬŮŰŲùúûüũūŭůűų", "uuuuuuuuuuuuuuuuuuuu",
		"Ŵŵ", "ww",
		"ÝŸŶýÿŷ", "yyyyyy",
		"ŹŻŽźżž", "zzzzzz",
	}
	m := map[rune]rune{}
	for i := 0; i < len(pairs); i += 2 {
		from, to := []rune(pairs[i]), []rune(pairs[i+1])
		for j, r := range from {
			m[r] = to[j]
		}
	}
	return m
}()

// fold lower-cases, strips accents and combining marks, and collapses spaces.
func fold(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		if base, ok := accents[r]; ok {
			r = base
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}
