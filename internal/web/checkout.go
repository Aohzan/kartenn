package web

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/card"
)

// checkoutPage is the Data of templates/card_checkout.html: the codes of a
// card, large, for the cashier.
type checkoutPage struct {
	Card    cardView
	Secrets card.Secrets
	// Square tells whether the barcode is a matrix (QR, Data Matrix,
	// Aztec): it is drawn smaller than a linear one.
	Square bool
}

// checkout serves GET /cards/{id}/checkout.
func (s *Server) checkout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	c, ok := s.readCard(w, r)
	if !ok {
		return
	}
	if !c.HasCodes() {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	secrets, err := s.opts.Cards.Secrets(ctx, user.ID, c.ID)
	if err != nil {
		s.cardError(w, r, err)
		return
	}
	// Who saw the codes of which card, never the codes.
	slog.InfoContext(ctx, "card codes shown", "card", c.ID, "user", user.ID)
	s.render(w, r, http.StatusOK, "card_checkout", checkoutPage{
		Card: s.newCardView(c), Secrets: secrets, Square: c.BarcodeFormat.Square(),
	})
}

// barcode serves GET /cards/{id}/barcode: the PNG of the barcode, black on
// white whatever the theme.
func (s *Server) barcode(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	c, ok := s.readCard(w, r)
	if !ok {
		return
	}
	if !c.HasBarcode() {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	secrets, err := s.opts.Cards.Secrets(ctx, user.ID, c.ID)
	if err != nil {
		s.cardError(w, r, err)
		return
	}
	png, err := barcode.PNG(c.BarcodeFormat, secrets.Barcode())
	if err != nil {
		// The errors of the barcode package never repeat the value.
		s.serverError(w, r, err)
		return
	}
	// The image carries a code: who saw it, never the code.
	slog.InfoContext(ctx, "card codes shown", "card", c.ID, "user", user.ID, "view", "barcode")
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("Content-Length", strconv.Itoa(len(png)))
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(png) // only fails when the client is gone
}
