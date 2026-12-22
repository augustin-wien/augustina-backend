package paymentprovider

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizePaymentCountryCode(t *testing.T) {
	for in, want := range map[string]string{"AT": "AT", "de": "DE", " ch ": "CH"} {
		got, err := NormalizePaymentCountryCode(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got)
	}
	for _, in := range []string{"", " ", "A", "AUT", "D1", "de-DE", "Ö1"} {
		_, err := NormalizePaymentCountryCode(in)
		require.Error(t, err, in)
	}
}

func TestNormalizePaymentLanguage(t *testing.T) {
	for in, want := range map[string]string{"de-AT": "de-AT", "de-de": "de-DE", " EN-gb ": "en-GB"} {
		got, err := NormalizePaymentLanguage(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got)
	}
	for _, in := range []string{"", "de", "de_DE", "deu-DE", "de-DEU", "de-DE-x", "d1-DE", "-", "de-"} {
		_, err := NormalizePaymentLanguage(in)
		require.Error(t, err, in)
	}
}
