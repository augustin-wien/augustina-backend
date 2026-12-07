package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"mime/multipart"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/stretchr/testify/require"
)

func TestCampaigns(t *testing.T) {
	utils.CheckError(t, database.Db.InitEmptyTestDb())
	itemID, err := strconv.Atoi(CreateTestItem(t, "Campaign item", 800, "", ""))
	utils.CheckError(t, err)

	now := time.Now()
	past, future := now.Add(-time.Hour), now.Add(time.Hour)

	create := func(in CampaignInput, status int) Campaign {
		res := utils.TestRequestWithAuth(t, r, "POST", "/api/campaigns/", in, status, adminUserToken)
		var c Campaign
		if status == 200 {
			utils.CheckError(t, json.Unmarshal(res.Body.Bytes(), &c))
		}
		return c
	}
	active := func() []PublicCampaign {
		res := utils.TestRequest(t, r, "GET", "/api/campaigns/active/", nil, 200)
		var list []PublicCampaign
		utils.CheckError(t, json.Unmarshal(res.Body.Bytes(), &list))
		return list
	}

	// Validation
	create(CampaignInput{ItemID: itemID}, 400)
	create(CampaignInput{Name: "no item"}, 400)
	create(CampaignInput{Name: "bad period", ItemID: itemID, StartsAt: &future, EndsAt: &past}, 400)

	running := create(CampaignInput{Name: "running", ItemID: itemID, Title: "Neu!", Text: "Text", StartsAt: &past, EndsAt: &future, Enabled: true}, 200)
	create(CampaignInput{Name: "switched off", ItemID: itemID, Enabled: true}, 200)
	upcoming := create(CampaignInput{Name: "upcoming", ItemID: itemID, StartsAt: &future, Enabled: true}, 200)

	// Switch the second one off again
	list := []Campaign{}
	res := utils.TestRequestWithAuth(t, r, "GET", "/api/campaigns/", nil, 200, adminUserToken)
	utils.CheckError(t, json.Unmarshal(res.Body.Bytes(), &list))
	require.Len(t, list, 3)
	off := list[1]
	require.Equal(t, "switched off", off.Name)
	off.Enabled = false
	utils.TestRequestWithAuth(t, r, "PUT", fmt.Sprintf("/api/campaigns/%d/", off.ID), off.CampaignInput, 200, adminUserToken)

	got := active()
	require.Len(t, got, 1)
	require.Equal(t, running.ID, got[0].ID)
	require.Equal(t, "Neu!", got[0].Title)

	// Counters: only active campaigns count
	utils.TestRequest(t, r, "POST", fmt.Sprintf("/api/campaigns/%d/view/", running.ID), nil, 200)
	utils.TestRequest(t, r, "POST", fmt.Sprintf("/api/campaigns/%d/view/", running.ID), nil, 200)
	utils.TestRequest(t, r, "POST", fmt.Sprintf("/api/campaigns/%d/click/", running.ID), nil, 200)
	utils.TestRequest(t, r, "POST", fmt.Sprintf("/api/campaigns/%d/view/", off.ID), nil, 404)
	utils.TestRequest(t, r, "POST", fmt.Sprintf("/api/campaigns/%d/click/", upcoming.ID), nil, 404)

	res = utils.TestRequestWithAuth(t, r, "GET", "/api/campaigns/", nil, 200, adminUserToken)
	utils.CheckError(t, json.Unmarshal(res.Body.Bytes(), &list))
	byID := map[int]Campaign{}
	for _, c := range list {
		byID[c.ID] = c
	}
	require.Equal(t, 2, byID[running.ID].Views)
	require.Equal(t, 1, byID[running.ID].Clicks)
	require.Equal(t, 0, byID[off.ID].Views)

	// Updating keeps the counters
	in := byID[running.ID].CampaignInput
	in.Title = "Anders"
	res = utils.TestRequestWithAuth(t, r, "PUT", fmt.Sprintf("/api/campaigns/%d/", running.ID), in, 200, adminUserToken)
	var updated Campaign
	utils.CheckError(t, json.Unmarshal(res.Body.Bytes(), &updated))
	require.Equal(t, "Anders", updated.Title)
	require.Equal(t, 2, updated.Views)
	require.Equal(t, 1, updated.Clicks)

	// Admin routes need auth
	utils.TestRequest(t, r, "GET", "/api/campaigns/", nil, 401)

	// Delete
	utils.TestRequestWithAuth(t, r, "DELETE", fmt.Sprintf("/api/campaigns/%d/", running.ID), nil, 200, adminUserToken)
	utils.TestRequestWithAuth(t, r, "DELETE", fmt.Sprintf("/api/campaigns/%d/", running.ID), nil, 404, adminUserToken)
	utils.TestRequestWithAuth(t, r, "PUT", fmt.Sprintf("/api/campaigns/%d/", running.ID), in, 404, adminUserToken)
	require.Len(t, active(), 0)
}

func uploadCampaignImage(t *testing.T, id int, data []byte, status int) Campaign {
	body := new(bytes.Buffer)
	w := multipart.NewWriter(body)
	f, err := w.CreateFormFile("Image", "campaign.png")
	require.NoError(t, err)
	_, err = f.Write(data)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	res := utils.TestRequestMultiPartWithAuth(t, r, "POST", fmt.Sprintf("/api/campaigns/%d/image/", id), body, w.FormDataContentType(), status, adminUserToken)
	var c Campaign
	if status == 200 {
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &c))
	}
	return c
}

func TestCampaignImage(t *testing.T) {
	utils.CheckError(t, database.Db.InitEmptyTestDb())
	itemID, err := strconv.Atoi(CreateTestItem(t, "Campaign image item", 800, "", ""))
	utils.CheckError(t, err)

	res := utils.TestRequestWithAuth(t, r, "POST", "/api/campaigns/", CampaignInput{Name: "with image", ItemID: itemID, Enabled: true}, 200, adminUserToken)
	var c Campaign
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &c))
	require.Empty(t, c.Image)

	var photo bytes.Buffer
	require.NoError(t, png.Encode(&photo, image.NewNRGBA(image.Rect(0, 0, 20, 10))))

	uploadCampaignImage(t, c.ID, []byte("<html>no image</html>"), 400)
	uploadCampaignImage(t, c.ID, append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, maxSteckbriefImageSize)...), 400)
	uploadCampaignImage(t, 999999, photo.Bytes(), 404)
	utils.TestRequestWithAuth(t, r, "POST", fmt.Sprintf("/api/campaigns/%d/image/", c.ID), nil, 400, adminUserToken)
	utils.TestRequestWithAuth(t, r, "POST", "/api/campaigns/abc/image/", nil, 400, adminUserToken)
	utils.TestRequestWithAuth(t, r, "DELETE", "/api/campaigns/abc/image/", nil, 400, adminUserToken)

	// An image that cannot be decoded is still stored, only without a thumbnail
	broken := uploadCampaignImage(t, c.ID, []byte("RIFF\x00\x00\x00\x00WEBPVP8 broken"), 200)
	require.Regexp(t, `^img/campaign_[a-z0-9]+_0\.webp$`, broken.Image)
	require.NoFileExists(t, filepath.Join(thumbnailDir, filepath.Base(broken.Image)))

	first := uploadCampaignImage(t, c.ID, photo.Bytes(), 200)
	require.NoFileExists(t, broken.Image)
	require.Regexp(t, `^img/campaign_[a-z0-9]+_0\.png$`, first.Image)
	require.FileExists(t, first.Image)

	// Shown to the shop
	res = utils.TestRequest(t, r, "GET", "/api/campaigns/active/", nil, 200)
	var active []PublicCampaign
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &active))
	require.Len(t, active, 1)
	require.Equal(t, first.Image, active[0].Image)

	// Editing the campaign keeps the image
	res = utils.TestRequestWithAuth(t, r, "PUT", fmt.Sprintf("/api/campaigns/%d/", c.ID), first.CampaignInput, 200, adminUserToken)
	var updated Campaign
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &updated))
	require.Equal(t, first.Image, updated.Image)

	// A new upload replaces the old file
	second := uploadCampaignImage(t, c.ID, photo.Bytes(), 200)
	require.NotEqual(t, first.Image, second.Image)
	require.NoFileExists(t, first.Image)
	require.FileExists(t, second.Image)

	res = utils.TestRequestWithAuth(t, r, "DELETE", fmt.Sprintf("/api/campaigns/%d/image/", c.ID), nil, 200, adminUserToken)
	var cleared Campaign
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &cleared))
	require.Empty(t, cleared.Image)
	require.NoFileExists(t, second.Image)
	utils.TestRequestWithAuth(t, r, "DELETE", "/api/campaigns/999999/image/", nil, 404, adminUserToken)

	// Deleting the campaign removes its image
	third := uploadCampaignImage(t, c.ID, photo.Bytes(), 200)
	utils.TestRequestWithAuth(t, r, "DELETE", fmt.Sprintf("/api/campaigns/%d/", c.ID), nil, 200, adminUserToken)
	require.NoFileExists(t, third.Image)
	require.NoFileExists(t, filepath.Join(thumbnailDir, filepath.Base(third.Image)))

	utils.TestRequest(t, r, "POST", fmt.Sprintf("/api/campaigns/%d/image/", c.ID), nil, 401)
}

func TestItemInCampaignCannotBeDisabledOrDeleted(t *testing.T) {
	utils.CheckError(t, database.Db.InitEmptyTestDb())
	itemID, err := strconv.Atoi(CreateTestItem(t, "Advertised item", 800, "", ""))
	utils.CheckError(t, err)

	now := time.Now()
	soon, endedStart, endedEnd := now.Add(time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour)
	res := utils.TestRequestWithAuth(t, r, "POST", "/api/campaigns/", CampaignInput{Name: "scheduled", ItemID: itemID, StartsAt: &soon, Enabled: true}, 200, adminUserToken)
	var c Campaign
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &c))
	utils.TestRequestWithAuth(t, r, "POST", "/api/campaigns/", CampaignInput{Name: "ended", ItemID: itemID, StartsAt: &endedStart, EndsAt: &endedEnd, Enabled: true}, 200, adminUserToken)
	utils.TestRequestWithAuth(t, r, "POST", "/api/campaigns/", CampaignInput{Name: "off", ItemID: itemID}, 200, adminUserToken)

	disable := func(status int) string {
		body := new(bytes.Buffer)
		w := multipart.NewWriter(body)
		require.NoError(t, w.WriteField("Disabled", "true"))
		require.NoError(t, w.Close())
		res := utils.TestRequestMultiPartWithAuth(t, r, "PUT", fmt.Sprintf("/api/items/%d/", itemID), body, w.FormDataContentType(), status, adminUserToken)
		return res.Body.String()
	}

	var refused struct {
		Error struct {
			Campaigns []CampaignRef `json:"campaigns"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(disable(409)), &refused))
	require.Equal(t, []CampaignRef{{ID: c.ID, Name: "scheduled"}}, refused.Error.Campaigns)
	res = utils.TestRequestWithAuth(t, r, "DELETE", fmt.Sprintf("/api/items/%d/", itemID), nil, 409, adminUserToken)
	require.Contains(t, res.Body.String(), `"scheduled"`)

	c.Enabled = false
	utils.TestRequestWithAuth(t, r, "PUT", fmt.Sprintf("/api/campaigns/%d/", c.ID), c.CampaignInput, 200, adminUserToken)
	disable(200)
	utils.TestRequestWithAuth(t, r, "DELETE", fmt.Sprintf("/api/items/%d/", itemID), nil, 204, adminUserToken)
}
