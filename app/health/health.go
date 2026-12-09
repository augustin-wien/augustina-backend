// Package health holds the results of the system checks shown in the backoffice
package health

// Check states, ordered from good to bad
const (
	OK      = "ok"
	Warning = "warning"
	Error   = "error"
)

// Check is the result of one check
type Check struct {
	ID      string
	Title   string
	Status  string
	Message string
	Details []string
}

// Section groups the checks of one service, e.g. Keycloak
type Section struct {
	ID      string
	Title   string
	Summary string
	Status  string
	Checks  []Check
}

// NewSection returns a section without checks, which is OK until a check fails
func NewSection(id, title, summary string) Section {
	return Section{ID: id, Title: title, Summary: summary, Status: OK, Checks: []Check{}}
}

// Add appends a check and lowers the status of the section to its status
func (s *Section) Add(c Check) {
	s.Checks = append(s.Checks, c)
	s.Status = Worst(s.Status, c.Status)
}

// Report is the result of all system checks
type Report struct {
	Status   string
	Sections []Section
}

// NewReport returns a report without sections
func NewReport() Report {
	return Report{Status: OK, Sections: []Section{}}
}

// Add appends a section and lowers the overall status to its status
func (r *Report) Add(s Section) {
	r.Sections = append(r.Sections, s)
	r.Status = Worst(r.Status, s.Status)
}

// Worst returns the worse of two states
func Worst(a, b string) string {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func rank(status string) int {
	switch status {
	case Error:
		return 2
	case Warning:
		return 1
	}
	return 0
}
