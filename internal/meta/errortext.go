package meta

import "fmt"

// ErrorText is a Meta error code in plain words for the ledger, one case per
// row of design §8.7. Code 0 is an HTTP 5xx with no Graph error, or a timeout.
// Code -1 reaches the ledger only when Meta's refusal of a second private
// reply was not recognised (S7), so it reads as that refusal.
func ErrorText(code, subcode int) string {
	switch code {
	case 4, 17, 32, 613, 80002:
		return "Instagram rate limit"
	case -1:
		return "already replied to this comment"
	case 100:
		if subcode == 2534001 || subcode == 2534014 {
			return "person unavailable"
		}
	case 551:
		return "person unavailable"
	case 368:
		return "account temporarily blocked by Instagram"
	case 190:
		return "access token expired — reconnect the account"
	case 10, 200, 230:
		return "permission missing"
	case 0, 1, 2:
		return "Instagram did not answer"
	}
	return fmt.Sprintf("Instagram error %d", code)
}
