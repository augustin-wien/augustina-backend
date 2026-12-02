package database

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTrackCampaignUnknownCounter(t *testing.T) {
	counted, err := Db.TrackCampaign(1, CampaignCounter("share"), time.Now())
	require.EqualError(t, err, "unknown counter")
	require.False(t, counted)
}
