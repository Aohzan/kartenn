package mcpserver

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/naming"
)

// maxCards bounds the cards search_cards returns.
const maxCards = 200

type noInput struct{}

type searchInput struct {
	WalletID       int64  `json:"wallet_id,omitempty" jsonschema:"only the cards of this wallet (see list_wallets)"`
	Brand          string `json:"brand,omitempty" jsonschema:"only the cards whose brand contains this text, case ignored"`
	Kind           string `json:"kind,omitempty" jsonschema:"only the cards of this kind"`
	Status         string `json:"status,omitempty" jsonschema:"active (default: not archived, used nor expired), used, expired, archived or all"`
	ExpiringBefore string `json:"expiring_before,omitempty" jsonschema:"only the cards that expire on or before this day (YYYY-MM-DD)"`
	Query          string `json:"query,omitempty" jsonschema:"text searched in the brand, label, notes, provider and last 4 characters of the number"`
}

type cardInput struct {
	CardID int64 `json:"card_id" jsonschema:"the id of the card (see search_cards)"`
}

type providersInput struct {
	Details bool `json:"details,omitempty" jsonschema:"also return the fees and limits of each provider, free texts written by the users"`
}

type offersInput struct {
	BrandID    int64 `json:"brand_id,omitempty" jsonschema:"only the offers on this brand (see list_brands)"`
	ProviderID int64 `json:"provider_id,omitempty" jsonschema:"only the offers of this provider (see list_providers)"`
	Notes      bool  `json:"notes,omitempty" jsonschema:"also return the notes of each offer, free texts written by the users"`
}

func enum(values ...string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func kinds() []any {
	out := make([]any, len(card.Kinds))
	for i, k := range card.Kinds {
		out[i] = string(k)
	}
	return out
}

func (s *Server) addReadTools() {
	addTool(s, toolDef{
		name: "list_wallets", title: "List wallets", userTexts: true,
		description: "The wallets of the user: the personal one and the shared ones, with their members and the user's role (owner or member). A card belongs to one wallet.",
	}, s.listWallets)
	addTool(s, toolDef{
		name: "search_cards", title: "Search cards", userTexts: true,
		description: "The cards of the user's wallets, soonest expiry first: kind (gift card with a balance, single-use voucher, loyalty card), brand, wallet, face value, price paid, discount, balance, status, expiry and the last 4 characters of the number. " +
			"Without arguments, the active cards. Notes are left out: get_card gives them.",
		schema: func(sc *jsonschema.Schema) {
			sc.Properties["kind"].Enum = kinds()
			sc.Properties["status"].Enum = enum(statusActive, statusUsed, statusExpired, statusArchived, "all")
			sc.Properties["expiring_before"].Format = "date"
		},
	}, s.searchCards)
	addTool(s, toolDef{
		name: "get_card", title: "Get a card", userTexts: true,
		description: "A card with its notes, its spendings (gift cards), its attached files (names only) and the other cards of the user with the same number. Never its number, PIN nor barcode value: only the last 4 characters of the number.",
	}, s.getCard)
	addTool(s, toolDef{
		name: "list_brands", title: "List brands", userTexts: true,
		description: "The brands of the instance (shops and chains), with the barcode format their cards usually have.",
	}, s.listBrands)
	addTool(s, toolDef{
		name: "list_providers", title: "List providers", userTexts: true,
		description: "The providers the cards are bought from at a discount (works councils, banks, resellers); with details=true, their fees and limits as the users wrote them.",
	}, s.listProviders)
	addTool(s, toolDef{
		name: "list_offers", title: "List offers", userTexts: true,
		description: "The discounts of the providers on the brands, entered by hand by the users: discount in percent, fee per card, face values sold and the day the offer was last checked; with notes=true, the notes of the offers. best marks the cheapest offer of each brand for a 50 euros card.",
	}, s.listOffers)
}

func (s *Server) listWallets(ctx context.Context, c *call, _ noInput) (any, error) {
	ws, err := s.opts.Wallets.List(ctx, c.key.UserID)
	if err != nil {
		return nil, err
	}
	out := make([]walletJSON, 0, len(ws))
	for _, w := range ws {
		out = append(out, toWalletJSON(w))
	}
	return map[string]any{"wallets": out}, nil
}

// secrets returns the codes of a card, to redact them from its texts.
func (s *Server) secrets(ctx context.Context, userID, cardID int64) (card.Secrets, error) {
	if !s.opts.Cards.Enabled() {
		return card.Secrets{}, nil
	}
	return s.opts.Cards.Secrets(ctx, userID, cardID)
}

// parseDay parses a day of the arguments.
func parseDay(field, value string) (time.Time, error) {
	t, err := time.Parse(dateLayout, strings.TrimSpace(value))
	if err != nil || t.Year() < 2000 || t.Year() > 9999 {
		return time.Time{}, errorf("invalid arguments: %s must be a day as 2027-03-31", field)
	}
	return t, nil
}

func (s *Server) searchCards(ctx context.Context, c *call, in searchInput) (any, error) {
	user := c.key.UserID
	if in.Status == "" {
		in.Status = statusActive
	}
	if !slices.Contains([]string{statusActive, statusUsed, statusExpired, statusArchived, "all"}, in.Status) {
		return nil, toolError("invalid arguments: status must be active, used, expired, archived or all")
	}
	if in.Kind != "" && !card.Kind(in.Kind).Valid() {
		return nil, toolError("invalid arguments: kind must be gift, voucher or loyalty")
	}
	var before time.Time
	if in.ExpiringBefore != "" {
		var err error
		if before, err = parseDay("expiring_before", in.ExpiringBefore); err != nil {
			return nil, err
		}
	}
	if in.WalletID != 0 {
		if _, err := s.opts.Wallets.Get(ctx, user, in.WalletID); err != nil {
			return nil, err
		}
	}
	var cards []card.Card
	for _, archived := range []bool{false, true} {
		if archived && in.Status != statusArchived && in.Status != "all" {
			continue
		}
		list, err := s.opts.Cards.List(ctx, user, card.Filter{WalletID: in.WalletID, Archived: archived})
		if err != nil {
			return nil, err
		}
		cards = append(cards, list...)
	}
	today := s.today()
	brand, query := naming.Key(in.Brand), strings.ToLower(strings.TrimSpace(in.Query))
	out := []cardJSON{}
	var total int64
	truncated := false
	for _, cd := range cards {
		switch {
		case in.Status != "all" && status(cd, today) != in.Status,
			in.Kind != "" && string(cd.Kind) != in.Kind,
			brand != "" && !strings.Contains(naming.Key(cd.Brand), brand),
			!before.IsZero() && (!cd.HasExpiry() || cd.ExpiresOn.After(before)):
			continue
		}
		secrets, err := s.secrets(ctx, user, cd.ID)
		if err != nil {
			return nil, err
		}
		if query != "" && !matches(cd, secrets, query) {
			continue
		}
		if len(out) == maxCards {
			truncated = true
			break
		}
		out = append(out, s.toJSON(cd, today, secrets, false))
		total += cd.Value()
	}
	result := map[string]any{"count": len(out), "total_value": amount(total), "cards": out}
	if truncated {
		result["truncated"] = true
	}
	return result, nil
}

// matches tells whether a card holds the text of a search, in lower case.
// The label and notes are searched with their codes hidden, as they are
// shown: otherwise searches would guess a code written in them character
// by character.
func matches(c card.Card, secrets card.Secrets, query string) bool {
	for _, field := range []string{c.Brand, redact(c.Label, secrets), redact(c.Notes, secrets), c.ProviderName, c.Last4} {
		if strings.Contains(strings.ToLower(field), query) {
			return true
		}
	}
	return false
}

type transactionJSON struct {
	ID     int64  `json:"id"`
	Amount string `json:"amount"`
	On     string `json:"on"`
	Note   string `json:"note,omitempty"`
	By     string `json:"by,omitempty"`
}

type attachmentJSON struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Size    int64  `json:"size"`
	AddedOn string `json:"added_on"`
}

type duplicateJSON struct {
	ID     int64     `json:"id"`
	Brand  string    `json:"brand"`
	Wallet walletRef `json:"wallet"`
	Status string    `json:"status"`
}

func (s *Server) getCard(ctx context.Context, c *call, in cardInput) (any, error) {
	user := c.key.UserID
	cd, err := s.opts.Cards.Get(ctx, user, in.CardID)
	if err != nil {
		return nil, err
	}
	c.cardID = cd.ID
	secrets, err := s.secrets(ctx, user, cd.ID)
	if err != nil {
		return nil, err
	}
	today := s.today()
	out := map[string]any{"card": s.toJSON(cd, today, secrets, true)}
	if cd.Kind == card.Gift {
		ts, err := s.opts.Cards.Transactions(ctx, user, cd.ID)
		if err != nil {
			return nil, err
		}
		list := make([]transactionJSON, 0, len(ts))
		for _, t := range ts {
			list = append(list, transactionJSON{ID: t.ID, Amount: amount(t.Amount), On: day(t.On), Note: redact(t.Note, secrets), By: t.CreatedByName})
		}
		out["spendings"] = list
	}
	files, err := s.opts.Cards.Attachments(ctx, user, cd.ID)
	if err != nil {
		return nil, err
	}
	attachments := make([]attachmentJSON, 0, len(files))
	for _, f := range files {
		attachments = append(attachments, attachmentJSON{ID: f.ID, Name: redact(f.Name, secrets), Type: f.Type, Size: f.Size, AddedOn: day(f.CreatedAt)})
	}
	out["attachments"] = attachments
	dups, err := s.opts.Cards.Duplicates(ctx, user, cd.ID)
	if err != nil {
		return nil, err
	}
	if len(dups) > 0 {
		out["same_number"] = duplicates(dups, today)
	}
	return out, nil
}

func duplicates(cards []card.Card, today time.Time) []duplicateJSON {
	out := make([]duplicateJSON, 0, len(cards))
	for _, d := range cards {
		out = append(out, duplicateJSON{
			ID: d.ID, Brand: d.Brand, Status: status(d, today),
			Wallet: walletRef{ID: d.WalletID, Name: walletName(d.WalletName, d.WalletPersonal), Personal: d.WalletPersonal},
		})
	}
	return out
}

type brandJSON struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Color is the background of the brand's cards, "#rrggbb".
	Color         string `json:"color"`
	BarcodeFormat string `json:"barcode_format"`
	Logo          bool   `json:"logo,omitempty"`
	Version       int    `json:"version"`
}

func toBrandJSON(b catalog.Brand) brandJSON {
	return brandJSON{ID: b.ID, Name: b.Name, Color: b.Color, BarcodeFormat: string(b.BarcodeFormat), Logo: b.HasLogo(), Version: b.Version}
}

func (s *Server) listBrands(ctx context.Context, _ *call, _ noInput) (any, error) {
	brands, err := s.opts.Catalog.Brands(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]brandJSON, 0, len(brands))
	for _, b := range brands {
		out = append(out, toBrandJSON(b))
	}
	return map[string]any{"brands": out}, nil
}

type providerJSON struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url,omitempty"`
	Fees    string `json:"fees,omitempty"`
	Limits  string `json:"limits,omitempty"`
	Offers  int    `json:"offers"`
	Version int    `json:"version"`
}

// toProviderJSON converts a provider; details adds its fees and limits.
func toProviderJSON(p catalog.Provider, details bool) providerJSON {
	out := providerJSON{ID: p.ID, Name: p.Name, URL: p.URL, Offers: p.Offers, Version: p.Version}
	if details {
		out.Fees, out.Limits = p.Fees, p.Limits
	}
	return out
}

func (s *Server) listProviders(ctx context.Context, _ *call, in providersInput) (any, error) {
	providers, err := s.opts.Catalog.Providers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]providerJSON, 0, len(providers))
	for _, p := range providers {
		out = append(out, toProviderJSON(p, in.Details))
	}
	return map[string]any{"providers": out}, nil
}

func (s *Server) listOffers(ctx context.Context, _ *call, in offersInput) (any, error) {
	offers, err := s.opts.Catalog.Offers(ctx, catalog.OfferFilter{BrandID: in.BrandID, ProviderID: in.ProviderID})
	if err != nil {
		return nil, err
	}
	best := map[int64]catalog.Offer{}
	for _, o := range offers {
		if b, ok := best[o.Brand.ID]; !ok || catalog.CompareOffers(o, b, 0) < 0 {
			best[o.Brand.ID] = o
		}
	}
	out := make([]offerJSON, 0, len(offers))
	for _, o := range offers {
		j := toOfferJSON(o)
		j.Best = best[o.Brand.ID].ID == o.ID
		if !in.Notes {
			j.Notes = ""
		}
		out = append(out, j)
	}
	return map[string]any{"offers": out}, nil
}
