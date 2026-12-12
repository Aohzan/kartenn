package mcpserver

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/wallet"
)

// dateLayout is the layout of the days, in and out.
const dateLayout = time.DateOnly

// amount formats cents as euros: "47.50".
func amount(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

// percent formats thousandths as a percentage: "7.5".
func percent(milli int64) string {
	sign := ""
	if milli < 0 {
		sign, milli = "-", -milli
	}
	return sign + strconv.FormatInt(milli/10, 10) + "." + strconv.FormatInt(milli%10, 10)
}

func day(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(dateLayout)
}

// walletRef names the wallet of a card.
type walletRef struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Personal bool   `json:"personal,omitempty"`
}

// personalName stands for the name of a personal wallet, which has none.
const personalName = "Personal"

func walletName(name string, personal bool) string {
	if personal {
		return personalName
	}
	return name
}

// cardJSON is a card as the tools return it: the last 4 characters of its
// number, never a code.
type cardJSON struct {
	ID        int64     `json:"id"`
	Kind      card.Kind `json:"kind"`
	Brand     string    `json:"brand"`
	Label     string    `json:"label,omitempty"`
	Wallet    walletRef `json:"wallet"`
	Provider  string    `json:"provider,omitempty"`
	FaceValue string    `json:"face_value,omitempty"`
	PricePaid string    `json:"price_paid,omitempty"`
	// Discount is 1 - price paid / face value, in percent.
	Discount string `json:"discount,omitempty"`
	// Balance is what is left on a gift card.
	Balance string `json:"balance,omitempty"`
	// Value is what the card is still worth at the checkout.
	Value  string `json:"value,omitempty"`
	Status string `json:"status"`
	// ExpiresOn is the last valid day; DaysLeft counts the days to it.
	ExpiresOn   string `json:"expires_on,omitempty"`
	DaysLeft    *int   `json:"days_left,omitempty"`
	NumberLast4 string `json:"number_last4,omitempty"`
	HasNumber   bool   `json:"has_number"`
	HasPIN      bool   `json:"has_pin"`
	// Barcode is the format of the barcode, none without one.
	Barcode string `json:"barcode"`
	// UsedOn is the day a voucher was used.
	UsedOn     string `json:"used_on,omitempty"`
	ArchivedOn string `json:"archived_on,omitempty"`
	Notes      string `json:"notes,omitempty"`
	CreatedOn  string `json:"created_on"`
	// URL is the page of the card in Kartenn.
	URL string `json:"url"`
}

// Statuses of a card, as search_cards selects them.
const (
	statusActive   = "active"
	statusUsed     = "used"
	statusExpired  = "expired"
	statusArchived = "archived"
)

// status is the state of a card on a day: archived first, then used
// (spent or used voucher), expired, active.
func status(c card.Card, today time.Time) string {
	switch {
	case c.Archived():
		return statusArchived
	case c.Used():
		return statusUsed
	case c.HasExpiry() && c.ExpiresOn.Before(today):
		return statusExpired
	}
	return statusActive
}

// toJSON converts a card; secrets are its codes, removed from the texts
// written by the users, should one be there.
func (s *Server) toJSON(c card.Card, today time.Time, secrets card.Secrets, withNotes bool) cardJSON {
	out := cardJSON{
		ID: c.ID, Kind: c.Kind, Brand: c.Brand, Label: redact(c.Label, secrets),
		Wallet:   walletRef{ID: c.WalletID, Name: walletName(c.WalletName, c.WalletPersonal), Personal: c.WalletPersonal},
		Provider: c.ProviderName, Status: status(c, today), ExpiresOn: day(c.ExpiresOn),
		NumberLast4: c.Last4, HasNumber: c.HasNumber, HasPIN: c.HasPIN, Barcode: string(c.BarcodeFormat),
		ArchivedOn: day(c.ArchivedAt), CreatedOn: day(c.CreatedAt),
		URL: s.opts.BaseURL.JoinPath("/cards", strconv.FormatInt(c.ID, 10)).String(),
	}
	if c.Kind.HasValue() {
		out.FaceValue = amount(c.FaceValue)
		if c.PricePaid != nil {
			out.PricePaid = amount(*c.PricePaid)
		}
		if c.HasPrice() {
			out.Discount = percent(c.Discount())
		}
		out.Value = amount(c.Value())
	}
	if c.Kind == card.Gift {
		out.Balance = amount(c.Balance())
	}
	if c.HasExpiry() {
		days := int(c.ExpiresOn.Sub(today) / (24 * time.Hour))
		out.DaysLeft = &days
	}
	if c.Kind == card.Voucher {
		out.UsedOn = day(c.UsedAt)
	}
	if withNotes {
		out.Notes = redact(c.Notes, secrets)
	}
	return out
}

// redacted replaces a code found in a text written by a user.
const redacted = "[code hidden]"

// minRun is the length of a piece of a number or barcode value that
// redact hides: a user may have written part of it, its first digits say.
const minRun = 8

// minCode is the shortest code redact hides. A PIN of 3 characters is
// not hidden: it would hide every number of 3 digits of a note (amounts,
// days), and it is of little use without the card number.
const minCode = 4

// redact hides the codes of a card in a text: a user may have written one
// in its label, notes or file names. Case, spaces, dashes, dots and slashes
// are ignored; a PIN is hidden whole, and any run of minRun characters or
// more of the number or the barcode value too.
func redact(text string, secrets card.Secrets) string {
	type code struct {
		value []rune
		run   int
	}
	var codes []code
	for _, c := range []struct {
		value string
		whole bool
	}{{secrets.Number, false}, {secrets.BarcodeValue, false}, {secrets.PIN, true}} {
		v := []rune(card.Normalize(c.value))
		if len(v) < minCode {
			continue
		}
		run := min(minRun, len(v))
		if c.whole {
			run = len(v)
		}
		codes = append(codes, code{v, run})
	}
	if len(codes) == 0 {
		return text
	}
	var (
		out     strings.Builder
		written int
	)
	for _, seg := range segments(text) {
		hidden := make([]bool, len(seg))
		for _, c := range codes {
			markRuns(seg, c.value, c.run, hidden)
		}
		for i := 0; i < len(seg); {
			if !hidden[i] {
				i++
				continue
			}
			j := i
			for j+1 < len(seg) && hidden[j+1] {
				j++
			}
			out.WriteString(text[written:seg[i].start])
			out.WriteString(redacted)
			written = seg[j].end
			i = j + 1
		}
	}
	out.WriteString(text[written:])
	return out.String()
}

// codeChar is a letter or digit of a text, upper case, and its bytes.
type codeChar struct {
	r          rune
	start, end int
}

// segments splits a text into the runs of letters and digits that a code
// may span: separated by spaces, dashes, dots or slashes only.
func segments(text string) [][]codeChar {
	var (
		segs [][]codeChar
		cur  []codeChar
	)
	for i, r := range text {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			cur = append(cur, codeChar{unicode.ToUpper(r), i, i + utf8.RuneLen(r)})
		case unicode.IsSpace(r) || r == '-' || r == '.' || r == '/':
		default:
			if len(cur) > 0 {
				segs, cur = append(segs, cur), nil
			}
		}
	}
	if len(cur) > 0 {
		segs = append(segs, cur)
	}
	return segs
}

// markRuns marks the characters of seg that are in a common run of at
// least run characters with code.
func markRuns(seg []codeChar, code []rune, run int, hidden []bool) {
	// prev[j] and cur[j]: the length of the common run ending at the
	// current character of seg and at code[j-1].
	prev, cur := make([]int, len(code)+1), make([]int, len(code)+1)
	for i, c := range seg {
		for j := 1; j <= len(code); j++ {
			cur[j] = 0
			if c.r == code[j-1] {
				cur[j] = prev[j-1] + 1
			}
			if cur[j] >= run {
				for k := i - cur[j] + 1; k <= i; k++ {
					hidden[k] = true
				}
			}
		}
		prev, cur = cur, prev
	}
}

// walletJSON is a wallet of the user.
type walletJSON struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Personal bool     `json:"personal"`
	Role     string   `json:"role"`
	Members  []string `json:"members,omitempty"`
}

func toWalletJSON(w wallet.Wallet) walletJSON {
	out := walletJSON{ID: w.ID, Name: walletName(w.Name, w.Personal), Personal: w.Personal, Role: string(w.Role)}
	for _, m := range w.Members {
		name := m.Name
		if name == "" {
			name = m.Email
		}
		out.Members = append(out.Members, name)
	}
	return out
}

// offerJSON is an offer of a provider on a brand.
type offerJSON struct {
	ID       int64  `json:"id"`
	Provider string `json:"provider"`
	// ProviderID and BrandID let the assistant filter or create a card.
	ProviderID int64  `json:"provider_id"`
	Brand      string `json:"brand"`
	BrandID    int64  `json:"brand_id"`
	Discount   string `json:"discount"`
	Fee        string `json:"fee,omitempty"`
	MinAmount  string `json:"min_amount,omitempty"`
	MaxAmount  string `json:"max_amount,omitempty"`
	Notes      string `json:"notes,omitempty"`
	CheckedOn  string `json:"checked_on"`
	// Best tells the best offer of its brand.
	Best    bool `json:"best,omitempty"`
	Version int  `json:"version"`
}

func toOfferJSON(o catalog.Offer) offerJSON {
	out := offerJSON{
		ID: o.ID, Provider: o.ProviderName, ProviderID: o.ProviderID, Brand: o.Brand.Name, BrandID: o.Brand.ID,
		Discount: percent(o.Discount), Notes: o.Notes, CheckedOn: day(o.CheckedOn), Version: o.Version,
	}
	if o.Fee != 0 {
		out.Fee = amount(o.Fee)
	}
	if o.MinAmount != 0 {
		out.MinAmount = amount(o.MinAmount)
	}
	if o.MaxAmount != 0 {
		out.MaxAmount = amount(o.MaxAmount)
	}
	return out
}
