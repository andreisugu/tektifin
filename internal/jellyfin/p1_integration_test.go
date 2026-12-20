package jellyfin

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

func newP1IntegrationFixture(t *testing.T) *batch1Fixture {
	t.Helper()
	f := newBatch1Fixture(t)
	t.Cleanup(f.h.Close)
	return f
}

func TestP1SessionDeviceAndTaskRoutes(t *testing.T) {
	t.Parallel()
	f := newP1IntegrationFixture(t)
	caps := `{"PlayableMediaTypes":["Video"],"SupportedCommands":["PlayState","Play"],"SupportsMediaControl":true,"SupportsPersistentIdentifier":true,"SupportsRemoteControl":true}`
	if rec := f.do(http.MethodPost, "/Sessions/Capabilities/Full", f.kidTok, caps); rec.Code != http.StatusNoContent {
		t.Fatalf("capabilities = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodPost, "/Sessions/Viewing?itemId="+f.episode, f.kidTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("viewing = %d %s", rec.Code, rec.Body.String())
	}

	var sessions []SessionInfoDto
	if rec := f.do(http.MethodGet, "/Sessions", f.kidTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("sessions = %d %s", rec.Code, rec.Body.String())
	} else if err := json.Unmarshal(rec.Body.Bytes(), &sessions); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Capabilities == nil {
		t.Fatalf("session capabilities missing: %+v", sessions)
	}
	if sessions[0].RemoteEndPoint != "192.0.2.1" {
		t.Fatalf("session remote endpoint = %q, want request peer without port", sessions[0].RemoteEndPoint)
	}
	if len(sessions[0].SupportedCommands) != 2 || !sessions[0].SupportsMediaControl {
		t.Fatalf("session commands = %+v", sessions[0])
	}
	if sessions[0].SupportsRemoteControl {
		t.Fatal("remote control advertised before it is implemented")
	}
	rawCaps, err := json.Marshal(sessions[0].Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	var capFields map[string]any
	if err := json.Unmarshal(rawCaps, &capFields); err != nil {
		t.Fatal(err)
	}
	if _, present := capFields["SupportsRemoteControl"]; present {
		t.Fatalf("unofficial nested remote-control field emitted: %s", rawCaps)
	}
	if sessions[0].NowViewingItem == nil || sessions[0].NowViewingItem.Id != f.episode {
		t.Fatalf("NowViewingItem = %+v", sessions[0].NowViewingItem)
	}

	sess, _, err := f.st.LookupSession(f.kidTok)
	if err != nil {
		t.Fatal(err)
	}
	optionsPath := "/Devices/Options?id=" + sess.DeviceID
	if rec := f.do(http.MethodPost, optionsPath, f.adminTok, `{"CustomName":"Kids Tablet"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("device options post = %d %s", rec.Code, rec.Body.String())
	}
	var options DeviceOptionsDto
	if rec := f.do(http.MethodGet, optionsPath, f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("device options get = %d %s", rec.Code, rec.Body.String())
	} else if err := json.Unmarshal(rec.Body.Bytes(), &options); err != nil {
		t.Fatal(err)
	}
	if options.CustomName != "Kids Tablet" {
		t.Fatalf("device options = %+v", options)
	}
	sessions = nil
	if rec := f.do(http.MethodGet, "/Sessions", f.kidTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("sessions after custom name = %d %s", rec.Code, rec.Body.String())
	} else if err := json.Unmarshal(rec.Body.Bytes(), &sessions); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].DeviceName != "Kids Tablet" || !sessions[0].HasCustomDeviceName {
		t.Fatalf("session custom device name = %+v", sessions)
	}
	if rec := f.do(http.MethodGet, "/Devices", f.kidTok, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin devices = %d, want 403", rec.Code)
	}
	var devices DeviceInfoDtoQueryResult
	if rec := f.do(http.MethodGet, "/Devices?userId="+f.kid.ID, f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("devices = %d %s", rec.Code, rec.Body.String())
	} else if err := json.Unmarshal(rec.Body.Bytes(), &devices); err != nil {
		t.Fatal(err)
	}
	foundKidsDevice := false
	for _, device := range devices.Items {
		if device.Id == sess.DeviceID && device.CustomName == "Kids Tablet" && device.Capabilities != nil {
			foundKidsDevice = true
		}
	}
	if !foundKidsDevice {
		t.Fatalf("kids device missing from unfiltered admin list: %+v", devices)
	}

	for _, path := range []string{"/Auth/Providers", "/Auth/PasswordResetProviders", "/GetUtcTime", "/System/Endpoint"} {
		if rec := f.do(http.MethodGet, path, f.adminTok, ""); rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if rec := f.do(http.MethodGet, "/ScheduledTasks", f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("tasks = %d %s", rec.Code, rec.Body.String())
	}
	taskID := libraryScanTaskID()
	trigger := `[{"Type":"DailyTrigger","TimeOfDayTicks":43200000000}]`
	if rec := f.do(http.MethodPost, "/ScheduledTasks/"+taskID+"/Triggers", f.adminTok, trigger); rec.Code != http.StatusNoContent {
		t.Fatalf("trigger post = %d %s", rec.Code, rec.Body.String())
	}
	var task TaskInfo
	if rec := f.do(http.MethodGet, "/ScheduledTasks/"+taskID, f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("task get = %d", rec.Code)
	} else if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	if len(task.Triggers) != 1 || task.Triggers[0].Type != "DailyTrigger" {
		t.Fatalf("task triggers = %+v", task.Triggers)
	}
}

func TestP13RoutesRatingHydrationAndStopRetry(t *testing.T) {
	t.Parallel()
	f := newP1IntegrationFixture(t)
	it, err := f.st.GetItem(f.episode, "", false)
	if err != nil {
		t.Fatal(err)
	}
	it.RuntimeTicks = 1_000_000_000
	if err := f.st.UpsertItem(it); err != nil {
		t.Fatal(err)
	}

	start := "/PlayingItems/" + f.episode + "?playSessionId=integration-play"
	if rec := f.do(http.MethodPost, start, f.adminTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	progress := "/PlayingItems/" + f.episode + "/Progress?playSessionId=integration-play&positionTicks=950000000&isMuted=true&canSeek=false"
	if rec := f.do(http.MethodPost, progress, f.adminTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("progress = %d %s", rec.Code, rec.Body.String())
	}
	stop := "/PlayingItems/" + f.episode + "?playSessionId=integration-play&positionTicks=950000000"
	for i := 0; i < 2; i++ {
		if rec := f.do(http.MethodDelete, stop, f.adminTok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("stop %d = %d %s", i, rec.Code, rec.Body.String())
		}
	}
	after, err := f.st.GetItem(f.episode, f.admin.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if after.UserData == nil || after.UserData.PlayCount != 1 {
		t.Fatalf("play count after repeated stop = %+v", after.UserData)
	}
	history, err := f.st.ListWatchHistory(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 {
		t.Fatalf("history after repeated stop = %+v", history)
	}

	if rec := f.do(http.MethodPost, "/UserItems/"+f.movie1+"/Rating?likes=true", f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("rating = %d %s", rec.Code, rec.Body.String())
	}
	var item BaseItemDto
	if rec := f.do(http.MethodGet, "/Users/"+f.admin.ID+"/Items/"+f.movie1, f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("item get = %d %s", rec.Code, rec.Body.String())
	} else if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
		t.Fatal(err)
	}
	if item.UserData.Likes == nil || !*item.UserData.Likes {
		t.Fatalf("hydrated likes = %+v", item.UserData)
	}
	if rec := f.do(http.MethodDelete, "/UserItems/"+f.movie1+"/Rating", f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("rating delete = %d %s", rec.Code, rec.Body.String())
	}

	movie, err := f.st.GetItem(f.movie1, "", false)
	if err != nil {
		t.Fatal(err)
	}
	movie.Segments = []store.MediaSegment{{Type: "Intro", StartTicks: 0, EndTicks: 900_000_000}}
	if err := f.st.UpsertItem(movie); err != nil {
		t.Fatal(err)
	}
	var intros QueryResult
	if rec := f.do(http.MethodGet, "/Items/"+f.movie1+"/Intros", f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("intros = %d %s", rec.Code, rec.Body.String())
	} else if err := json.Unmarshal(rec.Body.Bytes(), &intros); err != nil {
		t.Fatal(err)
	}
	if len(intros.Items) != 1 || intros.Items[0].ExtraType != "Intro" {
		t.Fatalf("intros = %+v", intros)
	}
}

func TestP16FilterRoutesUseOfficialShapes(t *testing.T) {
	t.Parallel()
	f := newP1IntegrationFixture(t)
	var legacy store.FilterOptions
	if rec := f.do(http.MethodGet, "/Items/Filters", f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("legacy filters = %d", rec.Code)
	} else if err := json.Unmarshal(rec.Body.Bytes(), &legacy); err != nil {
		t.Fatal(err)
	}
	var filters QueryFiltersResponse
	if rec := f.do(http.MethodGet, "/Items/Filters2", f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("Filters2 = %d %s", rec.Code, rec.Body.String())
	} else if err := json.Unmarshal(rec.Body.Bytes(), &filters); err != nil {
		t.Fatal(err)
	}
	if len(legacy.Genres) == 0 || len(filters.Genres) == 0 || filters.Genres[0].Id == "" {
		t.Fatalf("legacy=%+v Filters2=%+v", legacy, filters)
	}
	if rec := f.do(http.MethodGet, "/UserViews/GroupingOptions", f.adminTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("grouping options = %d %s", rec.Code, rec.Body.String())
	}
}

func TestP16AuthKeyRoutesUseStableNumericID(t *testing.T) {
	t.Parallel()
	f := newP1IntegrationFixture(t)
	rec := f.do(http.MethodPost, "/Auth/Keys?app=Integration", f.adminTok, `{"Label":"router"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create key = %d %s", rec.Code, rec.Body.String())
	}
	var created AuthenticationInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Id <= 0 || created.AccessToken == nil || *created.AccessToken == "" {
		t.Fatalf("created key = %+v", created)
	}

	rec = f.do(http.MethodGet, "/Auth/Keys", f.adminTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list keys = %d %s", rec.Code, rec.Body.String())
	}
	var listed AuthenticationInfoQueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range listed.Items {
		if item.Id == created.Id {
			found = true
			if item.AccessToken != nil {
				t.Fatal("raw token exposed in key listing")
			}
		}
	}
	if !found {
		t.Fatalf("created rowid %d missing from listing: %+v", created.Id, listed.Items)
	}

	keyPath := "/Auth/Keys/" + strconv.FormatInt(created.Id, 10)
	if rec := f.do(http.MethodDelete, keyPath, f.adminTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke key = %d %s", rec.Code, rec.Body.String())
	}
	if _, _, err := f.st.LookupSession(*created.AccessToken); err == nil {
		t.Fatal("revoked API key still authenticates")
	}
}

func TestP15ImageRoutesReorderWithoutShadowing(t *testing.T) {
	t.Parallel()
	f := newP1IntegrationFixture(t)
	first := p15JPEG()
	second := append(p15PNG(), 1, 2, 3)
	base := "/Items/" + f.movie1 + "/Images/Backdrop/"
	for index, body := range map[string][]byte{"1": first, "2": second} {
		if rec := f.do(http.MethodPost, base+index, f.adminTok, string(body)); rec.Code != http.StatusNoContent {
			t.Fatalf("upload image %s = %d %s", index, rec.Code, rec.Body.String())
		}
	}
	if rec := f.do(http.MethodPost, base+"1/Index?newIndex=2", f.adminTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("reorder images = %d %s", rec.Code, rec.Body.String())
	}
	for index, want := range map[string][]byte{"1": second, "2": first} {
		rec := f.do(http.MethodGet, base+index, f.adminTok, "")
		if rec.Code != http.StatusOK || string(rec.Body.Bytes()) != string(want) {
			t.Fatalf("GET image %s after reorder = %d, bytes match=%v", index, rec.Code, string(rec.Body.Bytes()) == string(want))
		}
	}
}

func TestP15OfficialUserImageRoutes(t *testing.T) {
	t.Parallel()
	f := newP1IntegrationFixture(t)
	body := p15JPEG()
	if rec := f.do(http.MethodPost, "/UserImage", f.kidTok, string(body)); rec.Code != http.StatusNoContent {
		t.Fatalf("POST /UserImage = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodGet, "/UserImage", f.kidTok, ""); rec.Code != http.StatusOK || string(rec.Body.Bytes()) != string(body) {
		t.Fatalf("GET /UserImage = %d, bytes match=%v", rec.Code, string(rec.Body.Bytes()) == string(body))
	}
	if rec := f.do(http.MethodDelete, "/UserImage", f.kidTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /UserImage = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodGet, "/UserImage", f.kidTok, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET deleted /UserImage = %d, want 404", rec.Code)
	}
}
