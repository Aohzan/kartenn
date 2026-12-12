package mcpserver

import (
	"context"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/money"
	"github.com/Aohzan/kartenn/internal/naming"
)

type createInput struct {
	WalletID       int64  `json:"wallet_id,omitempty" jsonschema:"the wallet of the card (see list_wallets); the user's personal wallet when left out"`
	Kind           string `json:"kind" jsonschema:"gift: a gift card with a balance, spent in several times; voucher: used once, no balance; loyalty: a number and a barcode, no value"`
	Brand          string `json:"brand" jsonschema:"the shop or chain the card is spent at, spelled as list_brands does when it is there; a new brand is created otherwise"`
	Label          string `json:"label,omitempty" jsonschema:"a short description, such as the occasion; at most 80 characters"`
	FaceValue      string `json:"face_value,omitempty" jsonschema:"the value of a gift card or voucher, in euros: 50 or 47.50"`
	PricePaid      string `json:"price_paid,omitempty" jsonschema:"what the user paid for it, fees included, in euros"`
	Provider       string `json:"provider,omitempty" jsonschema:"the provider it was bought from, as list_providers names it; leave it out when it is not listed"`
	ExpiresOn      string `json:"expires_on,omitempty" jsonschema:"the last day the card is valid (YYYY-MM-DD)"`
	Number         string `json:"number,omitempty" jsonschema:"the card number, stored encrypted and never returned"`
	PIN            string `json:"pin,omitempty" jsonschema:"the PIN or security code, stored encrypted and never returned"`
	BarcodeFormat  string `json:"barcode_format,omitempty" jsonschema:"the format of the card's barcode; the brand's usual format when left out"`
	BarcodeValue   string `json:"barcode_value,omitempty" jsonschema:"what the barcode encodes when it is not the number; stored encrypted and never returned"`
	Notes          string `json:"notes,omitempty" jsonschema:"conditions of use, where it was bought...; at most 2000 characters; never a code"`
	AllowDuplicate bool   `json:"allow_duplicate,omitempty" jsonschema:"create the card even though the user has a card with the same number"`
}

type spendInput struct {
	CardID int64  `json:"card_id" jsonschema:"the id of the gift card"`
	Amount string `json:"amount" jsonschema:"what was spent, in euros: 12.90; more than the balance spends the balance"`
	On     string `json:"on,omitempty" jsonschema:"the day of the spending (YYYY-MM-DD), today when left out"`
	Note   string `json:"note,omitempty" jsonschema:"what was bought; at most 200 characters"`
}

type archiveInput struct {
	CardID  int64 `json:"card_id" jsonschema:"the id of the card"`
	Confirm bool  `json:"confirm,omitempty" jsonschema:"true to archive; without it, only describe what would happen"`
}

func formats() []any {
	out := make([]any, len(barcode.Formats))
	for i, f := range barcode.Formats {
		out[i] = string(f)
	}
	return out
}

func (s *Server) addWriteTools() {
	addTool(s, toolDef{
		name: "create_card", title: "Create a card", write: true, userTexts: true,
		description: "Record a card the user bought or received, for instance from its confirmation email. " +
			"When the user already has a card with the same number, nothing is created: the result lists those cards, and the card is created only when called again with allow_duplicate=true. " +
			"A key checks at most 30 card numbers an hour. " +
			"The number, PIN and barcode value are stored encrypted and never returned. Attach the PDF of the card with prepare_attachment_upload afterwards.",
		schema: func(sc *jsonschema.Schema) {
			sc.Properties["kind"].Enum = kinds()
			sc.Properties["barcode_format"].Enum = formats()
			sc.Properties["expires_on"].Format = "date"
		},
	}, s.createCard)
	addTool(s, toolDef{
		name: "record_spending", title: "Record a spending", write: true,
		description: "Record what was spent with a gift card, which lowers its balance. Not for vouchers nor loyalty cards, nor for an archived card.",
		schema:      func(sc *jsonschema.Schema) { sc.Properties["on"].Format = "date" },
	}, s.recordSpending)
	addTool(s, toolDef{
		name: "archive_card", title: "Archive a card", write: true, destructive: true, userTexts: true,
		description: "Archive a card the user no longer uses: it leaves the lists and the reminders, keeps its history, and the user can unarchive it in Kartenn. " +
			"Without confirm, only describes the card: show it to the user, and call again with confirm=true once they agree.",
	}, s.archiveCard)
	addTool(s, toolDef{
		name: "prepare_attachment_upload", title: "Prepare an attachment upload", write: true,
		description: "Get a single-use URL, valid 15 minutes, to attach a file (the PDF of an e-card, a photo of a ticket) to a card, so that the file never goes through the assistant. " +
			"Post the file there as the multipart field file, for instance with the curl command returned. PDF, PNG, JPEG or WebP, 10 MB at most, 10 files per card.",
	}, s.prepareUpload)
}

// personalWallet returns the id of the user's personal wallet.
func (s *Server) personalWallet(ctx context.Context, userID int64) (int64, error) {
	ws, err := s.opts.Wallets.List(ctx, userID)
	if err != nil {
		return 0, err
	}
	for _, w := range ws {
		if w.Personal {
			return w.ID, nil
		}
	}
	return 0, toolError("the user has no personal wallet yet: they must log in to Kartenn once")
}

func (s *Server) createCard(ctx context.Context, c *call, in createInput) (any, error) {
	user := c.key.UserID
	input := card.Input{
		WalletID: in.WalletID, Kind: card.Kind(in.Kind), Brand: in.Brand, Label: in.Label,
		Number: in.Number, PIN: in.PIN, BarcodeFormat: barcode.Format(in.BarcodeFormat), BarcodeValue: in.BarcodeValue, Notes: in.Notes,
	}
	if strings.TrimSpace(in.FaceValue) != "" {
		v, ok := money.Parse(in.FaceValue)
		if !ok {
			return nil, toolError("invalid arguments: face_value must be an amount in euros, such as 50 or 47.50")
		}
		input.FaceValue = v
	}
	if strings.TrimSpace(in.PricePaid) != "" {
		v, ok := money.Parse(in.PricePaid)
		if !ok {
			return nil, toolError("invalid arguments: price_paid must be an amount in euros, such as 50 or 47.50")
		}
		input.PricePaid = &v
	}
	if in.ExpiresOn != "" {
		t, err := parseDay("expires_on", in.ExpiresOn)
		if err != nil {
			return nil, err
		}
		input.ExpiresOn = t
	}
	if input.WalletID == 0 {
		id, err := s.personalWallet(ctx, user)
		if err != nil {
			return nil, err
		}
		input.WalletID = id
	} else if _, err := s.opts.Wallets.Get(ctx, user, input.WalletID); err != nil {
		return nil, err
	}
	if in.Provider != "" {
		id, err := s.providerID(ctx, in.Provider)
		if err != nil {
			return nil, err
		}
		input.ProviderID = id
	}
	if input.BarcodeFormat == "" && (in.Number != "" || in.BarcodeValue != "") {
		f, err := s.brandFormat(ctx, in.Brand)
		if err != nil {
			return nil, err
		}
		input.BarcodeFormat = f
	}
	today := s.today()
	if in.Number != "" {
		dups, err := s.checkNumber(ctx, c, in.Number)
		if err != nil {
			return nil, err
		}
		if len(dups) > 0 && !in.AllowDuplicate {
			c.outcome = apikey.Preview
			return map[string]any{
				"created":     false,
				"same_number": duplicates(dups, today),
				"message":     "The user already has a card with this number: nothing was created. Show them these cards; call again with allow_duplicate=true only if they want another one.",
			}, nil
		}
	}
	id, err := s.opts.Cards.Create(ctx, user, input)
	if err != nil {
		return nil, err
	}
	c.cardID = id
	cd, err := s.opts.Cards.Get(ctx, user, id)
	if err != nil {
		return nil, err
	}
	secrets, err := s.secrets(ctx, user, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"created": true, "card": s.toJSON(cd, today, secrets, true)}, nil
}

// numberCheck names the duplicate checks of create_card in the log of the
// calls; a key makes at most maxNumberChecks of them in numberCheckWindow.
const (
	numberCheck       = "number_check"
	maxNumberChecks   = 30
	numberCheckWindow = time.Hour
)

// checkNumber returns the cards of the user with a number. Whether a
// number is among the user's cards is a little secret: the checks of a key
// are counted, each logged with its own outcome (ok: no card, preview:
// cards found, denied: over the limit), so that nobody guesses numbers
// through create_card.
func (s *Server) checkNumber(ctx context.Context, c *call, number string) ([]card.Card, error) {
	n, err := s.opts.Keys.CountCalls(ctx, c.key.ID, numberCheck, s.opts.Now().Add(-numberCheckWindow))
	if err != nil {
		return nil, err
	}
	if n >= maxNumberChecks {
		err := errorf("this API key checked %d card numbers in the last hour, the most it may: try again later", maxNumberChecks)
		c.outcome = apikey.Denied
		s.log(ctx, numberCheck, &call{key: c.key, outcome: apikey.Denied}, err.Error())
		return nil, err
	}
	dups, err := s.opts.Cards.FindByNumber(ctx, c.key.UserID, number)
	if err != nil {
		return nil, err
	}
	check := &call{key: c.key, outcome: apikey.OK}
	if len(dups) > 0 {
		check.outcome = apikey.Preview
	}
	s.log(ctx, numberCheck, check, "")
	return dups, nil
}

// providerID finds a provider by its name, case and spaces ignored.
func (s *Server) providerID(ctx context.Context, name string) (int64, error) {
	providers, err := s.opts.Catalog.Providers(ctx)
	if err != nil {
		return 0, err
	}
	key := naming.Key(name)
	for _, p := range providers {
		if naming.Key(p.Name) == key {
			return p.ID, nil
		}
	}
	return 0, toolError("invalid arguments: provider is not a provider of the instance (see list_providers): leave it out, or ask the user to add it in Kartenn")
}

// brandFormat is the usual barcode format of a brand, none for a new one.
func (s *Server) brandFormat(ctx context.Context, name string) (barcode.Format, error) {
	brands, err := s.opts.Catalog.Brands(ctx)
	if err != nil {
		return "", err
	}
	key := naming.Key(name)
	for _, b := range brands {
		if naming.Key(b.Name) == key {
			return b.BarcodeFormat, nil
		}
	}
	return barcode.None, nil
}

func (s *Server) recordSpending(ctx context.Context, c *call, in spendInput) (any, error) {
	user := c.key.UserID
	v, ok := money.Parse(in.Amount)
	if !ok || v == 0 {
		return nil, toolError("invalid arguments: amount must be an amount in euros above 0, such as 12.90")
	}
	on := s.today()
	if in.On != "" {
		var err error
		if on, err = parseDay("on", in.On); err != nil {
			return nil, err
		}
	}
	_, recorded, err := s.opts.Cards.Spend(ctx, user, in.CardID, card.Spending{Amount: v, On: on, Note: in.Note})
	if err != nil {
		return nil, err
	}
	c.cardID = in.CardID
	cd, err := s.opts.Cards.Get(ctx, user, in.CardID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"recorded": amount(recorded), "balance": amount(cd.Balance())}
	if recorded < v {
		out["message"] = "The spending was above the balance: only the balance was recorded, and the card is spent."
	}
	return out, nil
}

func (s *Server) archiveCard(ctx context.Context, c *call, in archiveInput) (any, error) {
	user := c.key.UserID
	cd, err := s.opts.Cards.Get(ctx, user, in.CardID)
	if err != nil {
		return nil, err
	}
	c.cardID = cd.ID
	today := s.today()
	secrets, err := s.secrets(ctx, user, cd.ID)
	if err != nil {
		return nil, err
	}
	if cd.Archived() {
		return map[string]any{"archived": true, "card": s.toJSON(cd, today, secrets, false), "message": "The card was archived already."}, nil
	}
	if !in.Confirm {
		c.outcome = apikey.Preview
		return map[string]any{
			"archived": false,
			"card":     s.toJSON(cd, today, secrets, false),
			"message":  "Nothing was done. This card would be archived: show it to the user, and call again with confirm=true once they agree.",
		}, nil
	}
	if err := s.opts.Cards.SetArchived(ctx, user, cd.ID, true); err != nil {
		return nil, err
	}
	if cd, err = s.opts.Cards.Get(ctx, user, cd.ID); err != nil {
		return nil, err
	}
	return map[string]any{"archived": true, "card": s.toJSON(cd, today, secrets, false)}, nil
}

func (s *Server) prepareUpload(ctx context.Context, c *call, in cardInput) (any, error) {
	user := c.key.UserID
	cd, err := s.opts.Cards.Get(ctx, user, in.CardID)
	if err != nil {
		return nil, err
	}
	c.cardID = cd.ID
	files, err := s.opts.Cards.Attachments(ctx, user, cd.ID)
	if err != nil {
		return nil, err
	}
	if len(files) >= card.MaxFiles {
		return nil, errorf("the card has %d files already, the most it can have", card.MaxFiles)
	}
	token, expires, err := s.opts.Keys.PrepareUpload(ctx, c.key.ID, cd.ID)
	if err != nil {
		return nil, err
	}
	target := s.opts.BaseURL.JoinPath(UploadPath + token).String()
	return map[string]any{
		"url":        target,
		"method":     "POST",
		"field":      "file",
		"expires_at": expires.UTC().Format("2006-01-02T15:04:05Z"),
		"max_bytes":  card.MaxFileSize,
		"types":      card.FileTypes,
		"curl":       "curl -F 'file=@<path of the file>' " + target,
		"message":    "Run the curl command with the path of the file: the URL works once, within 15 minutes.",
	}, nil
}
