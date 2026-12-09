package health

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSectionKeepsWorstStatus(t *testing.T) {
	s := NewSection("id", "Title", "summary")
	require.Equal(t, OK, s.Status)
	require.NotNil(t, s.Checks)

	s.Add(Check{Status: Warning})
	require.Equal(t, Warning, s.Status)
	s.Add(Check{Status: Error})
	s.Add(Check{Status: OK})
	require.Equal(t, Error, s.Status)
	require.Len(t, s.Checks, 3)
}

func TestReportKeepsWorstStatus(t *testing.T) {
	r := NewReport()
	require.Equal(t, OK, r.Status)
	require.NotNil(t, r.Sections)

	r.Add(Section{Status: OK})
	require.Equal(t, OK, r.Status)
	r.Add(Section{Status: Warning})
	r.Add(Section{Status: OK})
	require.Equal(t, Warning, r.Status)
	require.Len(t, r.Sections, 3)
}

func TestWorst(t *testing.T) {
	require.Equal(t, Error, Worst(Error, Warning))
	require.Equal(t, Error, Worst(OK, Error))
	require.Equal(t, Warning, Worst(Warning, OK))
	require.Equal(t, OK, Worst(OK, "unknown"))
}
