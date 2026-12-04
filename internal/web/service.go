package web

// Service holds the logic the JSON API and the HTML pages share; both are
// thin layers over it (plan P2). Every method that reads or changes
// workspace data takes the session's workspace id.
type Service struct {
	d Deps
}

// NewService returns the service over d.
func NewService(d Deps) *Service { return &Service{d: d} }
