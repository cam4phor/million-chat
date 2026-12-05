package web_test

import (
	"os"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/web"
)

// prodBcryptCost is the cost as shipped, captured before TestMain lowers it.
var prodBcryptCost = web.BcryptCost

// TestMain makes password hashing cheap for every test in this package (R55);
// TestBcryptCost_ProductionDefault checks what ships.
func TestMain(m *testing.M) {
	web.BcryptCost = bcrypt.MinCost
	store.Rates.PrivateReplyStart = 200 // the queue tests were written for a 200/h greeting bucket
	os.Exit(m.Run())
}
