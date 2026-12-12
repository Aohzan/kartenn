package card

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSpend(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, _ := f.user("Alice")
	bob, _ := f.user("Bob")
	eve, _ := f.user("Eve")
	foyer := f.shared(alice, bob)
	id := f.create(alice, giftInput(foyer))
	day := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)

	first, got, err := f.store.Spend(ctx, bob, id, Spending{Amount: 1760, On: day, Note: " Chaussures "})
	if err != nil || got != 1760 || first == 0 {
		t.Fatalf("Spend = %d, %d, %v", first, got, err)
	}
	c, _ := f.store.Get(ctx, alice, id)
	if c.Spent != 1760 || c.Balance() != 1240 || c.Used() || c.Value() != 1240 {
		t.Errorf("after a spending: spent %d, balance %d, used %v", c.Spent, c.Balance(), c.Used())
	}
	list, err := f.store.Transactions(ctx, alice, id)
	if err != nil || len(list) != 1 {
		t.Fatalf("Transactions = %v, %v", list, err)
	}
	if tr := list[0]; tr.Amount != 1760 || tr.Note != "Chaussures" || tr.CreatedByName != "Bob" ||
		!tr.On.Equal(time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("transaction = %+v", tr)
	}

	// More than the balance spends the balance: the card is used.
	if tr, got, err := f.store.Spend(ctx, alice, id, Spending{Amount: 5000, On: day}); err != nil || got != 1240 || tr == first {
		t.Errorf("Spend over the balance = %d, %d, %v; want 1240", tr, got, err)
	}
	if c, _ := f.store.Get(ctx, alice, id); c.Balance() != 0 || !c.Used() || c.Value() != 0 {
		t.Errorf("spent card: balance %d, used %v", c.Balance(), c.Used())
	}
	if _, _, err := f.store.Spend(ctx, alice, id, Spending{Amount: 1, On: day}); !errors.Is(err, ErrEmpty) {
		t.Errorf("Spend on an empty card: %v, want ErrEmpty", err)
	}
	// A face value below what was spent is refused.
	in := giftInput(foyer)
	in.FaceValue = 2000
	var inv Invalid
	if err := f.store.Update(ctx, alice, id, 1, in); !errors.As(err, &inv) || inv["face_value"] != "face_value.spent" {
		t.Errorf("face value below the spending: %v", err)
	}

	// Deleting a spending gives the balance back.
	list, _ = f.store.Transactions(ctx, bob, id)
	if err := f.store.DeleteTransaction(ctx, eve, id, list[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("non-member deletes a transaction: %v, want ErrNotFound", err)
	}
	other := f.create(alice, giftInput(foyer))
	if err := f.store.DeleteTransaction(ctx, bob, other, list[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("transaction of another card: %v, want ErrNotFound", err)
	}
	if err := f.store.DeleteTransaction(ctx, bob, id, list[0].ID); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.store.Get(ctx, alice, id); c.Balance() != 1240 {
		t.Errorf("balance after deleting the last spending = %d, want 1240", c.Balance())
	}

	// Non-members, other kinds, archived cards and invalid spendings.
	if _, _, err := f.store.Spend(ctx, eve, id, Spending{Amount: 100, On: day}); !errors.Is(err, ErrNotFound) {
		t.Errorf("non-member spends: %v, want ErrNotFound", err)
	}
	if _, err := f.store.Transactions(ctx, eve, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("non-member lists the transactions: %v, want ErrNotFound", err)
	}
	voucher := giftInput(foyer)
	voucher.Kind = Voucher
	if _, _, err := f.store.Spend(ctx, alice, f.create(alice, voucher), Spending{Amount: 100, On: day}); !errors.Is(err, ErrKind) {
		t.Errorf("spend a voucher: %v, want ErrKind", err)
	}
	if _, _, err := f.store.Spend(ctx, alice, other, Spending{Amount: 100, On: day}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetArchived(ctx, alice, other, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.Spend(ctx, alice, other, Spending{Amount: 100, On: day}); !errors.Is(err, ErrArchived) {
		t.Errorf("spend an archived card: %v, want ErrArchived", err)
	}
	// An archived card keeps its history.
	kept, _ := f.store.Transactions(ctx, alice, other)
	if err := f.store.DeleteTransaction(ctx, alice, other, kept[0].ID); !errors.Is(err, ErrArchived) {
		t.Errorf("delete a transaction of an archived card: %v, want ErrArchived", err)
	}
	for name, sp := range map[string]Spending{
		"zero":      {Amount: 0, On: day},
		"too much":  {Amount: MaxAmount + 1, On: day},
		"no day":    {Amount: 100},
		"long note": {Amount: 100, On: day, Note: strings.Repeat("x", MaxNote+1)},
	} {
		_, _, err := f.store.Spend(ctx, alice, id, sp)
		if !errors.As(err, &inv) {
			t.Errorf("%s: %v, want Invalid", name, err)
		}
		for _, p := range inv {
			if !contains(SpendProblems, p) {
				t.Errorf("%s: problem %q is not in SpendProblems", name, p)
			}
		}
	}
}

func TestUseAVoucher(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	eve, _ := f.user("Eve")
	in := giftInput(personal)
	in.Kind = Voucher
	id := f.create(alice, in)
	if c, _ := f.store.Get(ctx, alice, id); c.Used() || c.Value() != 3000 || c.Balance() != 0 {
		t.Errorf("new voucher: used %v, value %d", c.Used(), c.Value())
	}
	if err := f.store.SetUsed(ctx, eve, id, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("non-member uses a voucher: %v, want ErrNotFound", err)
	}
	if err := f.store.SetUsed(ctx, alice, id, true); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.store.Get(ctx, alice, id); !c.Used() || c.Value() != 0 || !c.UsedAt.Equal(f.now) {
		t.Errorf("used voucher: used %v at %v, value %d", c.Used(), c.UsedAt, c.Value())
	}
	if err := f.store.SetUsed(ctx, alice, id, false); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.store.Get(ctx, alice, id); c.Used() {
		t.Error("the voucher is still used")
	}
	// An archived voucher stays as it is.
	if err := f.store.SetArchived(ctx, alice, id, true); err != nil {
		t.Fatal(err)
	}
	for _, used := range []bool{true, false} {
		if err := f.store.SetUsed(ctx, alice, id, used); !errors.Is(err, ErrArchived) {
			t.Errorf("SetUsed(%v) on an archived voucher: %v, want ErrArchived", used, err)
		}
	}
	if err := f.store.SetUsed(ctx, alice, f.create(alice, giftInput(personal)), true); !errors.Is(err, ErrKind) {
		t.Errorf("use a gift card: %v, want ErrKind", err)
	}
}
