package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/money"
)

// spendPage is the Data of templates/card_spend.html: the keypad of a
// spending.
type spendPage struct {
	Card cardView
	// Amount, On and Note are the values typed.
	Amount, On, Note string
	// Errors are the catalog keys of the invalid fields, by field.
	Errors map[string]string
	// Notice is the catalog key of a refused spending: archived or empty
	// card.
	Notice string
	// Keys are the keys of the keypad.
	Keys []string
}

// keypad lists the keys of the spending keypad, as in the mockup.
var keypad = []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "00", "0"}

// cardArchivedPage answers the changes that an archived card refuses.
var cardArchivedPage = errorPage{http.StatusConflict, "error.card_archived.title", "error.card_archived.text"}

// spendNotices are the catalog keys of the spendings the store refuses, by
// error: the store returns them unwrapped.
var spendNotices = map[error]string{
	card.ErrEmpty:    "spend.empty",
	card.ErrArchived: "spend.archived",
}

// spendForm serves GET /cards/{id}/spend: the keypad of a gift card.
func (s *Server) spendForm(w http.ResponseWriter, r *http.Request) {
	c, ok := s.readCard(w, r)
	if !ok {
		return
	}
	if c.Kind != card.Gift {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	page := spendPage{Card: s.newCardView(c), On: s.today().Format(dateLayout), Notice: spendNotices[spendRefusal(c)]}
	s.renderSpend(w, r, http.StatusOK, page)
}

// spendRefusal tells why a spending on the card would be refused, nil when
// it would not.
func spendRefusal(c card.Card) error {
	switch {
	case c.Archived():
		return card.ErrArchived
	case c.Balance() == 0:
		return card.ErrEmpty
	}
	return nil
}

func (s *Server) renderSpend(w http.ResponseWriter, r *http.Request, status int, page spendPage) {
	page.Keys = keypad
	s.render(w, r, status, "card_spend", page)
}

// today is the date of the day in the time zone of the instance, at 00:00
// UTC.
func (s *Server) today() time.Time {
	y, m, d := s.now().In(s.opts.TimeZone).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// spend serves POST /cards/{id}/transactions.
func (s *Server) spend(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	c, ok := s.readCard(w, r)
	if !ok {
		return
	}
	page := spendPage{
		Card: s.newCardView(c), Amount: r.PostFormValue("amount"), On: r.PostFormValue("on"), Note: r.PostFormValue("note"),
		Errors: map[string]string{},
	}
	if _, ok := r.PostForm["on"]; !ok {
		// The form of the card page has no day: today, in the time zone
		// of the instance when the spending is recorded.
		page.On = s.today().Format(dateLayout)
	}
	sp := card.Spending{Note: page.Note}
	var parsed bool
	if sp.Amount, parsed = money.Parse(page.Amount); !parsed || sp.Amount == 0 {
		page.Errors["amount"] = "spend.invalid.amount"
	}
	on, err := time.Parse(dateLayout, strings.TrimSpace(page.On))
	if err != nil {
		page.Errors["on"] = "spend.invalid.on"
	}
	sp.On = on
	if len(page.Errors) > 0 {
		s.renderSpend(w, r, http.StatusBadRequest, page)
		return
	}
	transaction, amount, err := s.opts.Cards.Spend(ctx, user.ID, c.ID, sp)
	var inv card.Invalid
	switch {
	case errors.As(err, &inv):
		for field, problem := range inv {
			page.Errors[field] = "spend.invalid." + problem
		}
		s.renderSpend(w, r, http.StatusBadRequest, page)
		return
	case spendNotices[err] != "":
		page.Notice = spendNotices[err]
		s.renderSpend(w, r, http.StatusConflict, page)
		return
	case err != nil:
		s.cardError(w, r, err)
		return
	}
	slog.InfoContext(ctx, "card spent", "card", c.ID, "user", user.ID, "amount", amount)
	if amount < sp.Amount {
		// The card page tells that only the balance was spent.
		redirect(w, r, fmt.Sprintf("%s?capped=%d", cardPath(c.ID), transaction))
		return
	}
	redirect(w, r, cardPath(c.ID))
}

// deleteTransaction serves POST /cards/{id}/transactions/{transaction}/delete.
func (s *Server) deleteTransaction(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	transaction, ok2 := parseID(r.PathValue("transaction"))
	if !ok || !ok2 {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	if err := s.opts.Cards.DeleteTransaction(r.Context(), user.ID, id, transaction); err != nil {
		s.cardError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "transaction deleted", "card", id, "transaction", transaction, "user", user.ID)
	redirect(w, r, cardPath(id))
}

// useVoucher serves POST /cards/{id}/use.
func (s *Server) useVoucher(w http.ResponseWriter, r *http.Request) {
	s.setUsed(w, r, true)
}

// unuseVoucher serves POST /cards/{id}/unuse.
func (s *Server) unuseVoucher(w http.ResponseWriter, r *http.Request) {
	s.setUsed(w, r, false)
}

func (s *Server) setUsed(w http.ResponseWriter, r *http.Request, used bool) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	if err := s.opts.Cards.SetUsed(r.Context(), user.ID, id, used); err != nil {
		s.cardError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "card changed", "card", id, "user", user.ID, "action", r.Pattern)
	redirect(w, r, cardPath(id))
}
