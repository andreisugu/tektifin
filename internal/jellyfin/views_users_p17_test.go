package jellyfin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func p17UsersList(t *testing.T, e *batch1Env, path, token string) ([]UserDto, string) {
	t.Helper()
	rec := e.do(http.MethodGet, path, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d body=%s, want 200", path, rec.Code, rec.Body.String())
	}
	var users []UserDto
	if err := json.Unmarshal(rec.Body.Bytes(), &users); err != nil {
		t.Fatalf("GET %s returned a non-array UserDto response: %v body=%s", path, err, rec.Body.String())
	}
	return users, rec.Body.String()
}

func p17UserNames(users []UserDto) []string {
	names := make([]string, 0, len(users))
	for _, user := range users {
		names = append(names, user.Name)
	}
	return names
}

func p17SeedUsersFilterFixture(t *testing.T, e *batch1Env) {
	t.Helper()
	if _, err := e.st.CreateUser("hidden", "", false, "auto"); err != nil {
		t.Fatalf("create hidden user: %v", err)
	}
	disabled, err := e.st.CreateUser("disabled", "disabled-password", false, "auto")
	if err != nil {
		t.Fatalf("create disabled user: %v", err)
	}
	rec := e.do(http.MethodPost, "/Users/"+disabled.ID+"/Policy", e.adminTok, []byte(`{"IsHidden":false,"IsDisabled":true}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("set disabled policy = %d body=%s, want 204", rec.Code, rec.Body.String())
	}
}

func TestP17ViewsIgnorePagingAndUnsupportedParams(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	baseline := p17ClientQuery(t, e, "/UserViews", e.adminTok)
	if len(baseline.Items) != 2 || baseline.TotalRecordCount != 2 || baseline.StartIndex != 0 {
		t.Fatalf("default Views = %+v, want two libraries at start zero", baseline)
	}
	// Official 10.10.7 captures show these parameters do not alter UserViews.
	for _, query := range []string{
		"?presetViews=true",
		"?presetViews=false",
		"?presetViews=abc",
		"?includeExternalContent=true",
		"?includeExternalContent=false",
		"?includeHidden=true",
		"?includeHidden=false",
		"?limit=1&startIndex=0",
		"?limit=0",
		"?limit=-1",
		"?startIndex=-1",
	} {
		t.Run(query, func(t *testing.T) {
			got := p17ClientQuery(t, e, "/UserViews"+query, e.adminTok)
			if !reflect.DeepEqual(got, baseline) {
				t.Fatalf("Views%s = %+v, want unchanged baseline %+v", query, got, baseline)
			}
		})
	}
}

func TestP17ViewsTargetACLPathPrecedenceAndPreferences(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	configuration := fmt.Sprintf(`{"OrderedViews":[%q,%q],"MyMediaExcludes":[%q]}`, e.movieLibID, e.showsLibID, e.showsLibID)
	if rec := e.do(http.MethodPost, "/Users/"+e.friend.ID+"/Configuration", e.friendTok, []byte(configuration)); rec.Code != http.StatusNoContent {
		t.Fatalf("configure friend = %d body=%s, want 204", rec.Code, rec.Body.String())
	}

	tests := []struct {
		name      string
		path      string
		token     string
		wantNames []string
	}{
		{name: "admin query uses target libraries", path: "/UserViews?userId=" + e.viewer.ID, token: e.adminTok, wantNames: []string{"Movies"}},
		{name: "path overrides query", path: "/Users/" + e.viewer.ID + "/Views?userId=" + e.admin.ID, token: e.adminTok, wantNames: []string{"Movies"}},
		{name: "self path uses caller", path: "/Users/" + e.viewer.ID + "/Views", token: e.viewerTok, wantNames: []string{"Movies"}},
		{name: "target exclusions", path: "/UserViews?userId=" + e.friend.ID, token: e.adminTok, wantNames: []string{"Movies"}},
		{name: "target order and include hidden", path: "/UserViews?userId=" + e.friend.ID + "&includeHidden=true", token: e.adminTok, wantNames: []string{"Movies", "Shows"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wire := p17ClientQuery(t, e, tt.path, tt.token)
			if got := p17ClientNames(wire); strings.Join(got, ",") != strings.Join(tt.wantNames, ",") {
				t.Fatalf("Views names = %v, want %v; full response=%+v", got, tt.wantNames, wire)
			}
		})
	}

	for _, path := range []string{
		"/UserViews?userId=" + e.admin.ID,
		"/Users/" + e.admin.ID + "/Views",
	} {
		rec := e.do(http.MethodGet, path, e.viewerTok, nil)
		assertProductionError(t, rec, http.StatusForbidden)
	}
	if rec := e.do(http.MethodGet, "/Users/"+e.admin.ID+"/UserViews", e.adminTok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /Users/{id}/UserViews = %d, want 404", rec.Code)
	}

	// The legacy mediafolders route remains caller-scoped and ignores userId.
	baseline := p17ClientQuery(t, e, "/library/mediafolders", e.adminTok)
	got := p17ClientQuery(t, e, "/library/mediafolders?userId="+e.viewer.ID, e.adminTok)
	if !reflect.DeepEqual(got, baseline) {
		t.Fatalf("mediafolders changed with userId: got %+v, want caller baseline %+v", got, baseline)
	}
}

func TestP17UsersHiddenDisabledFiltersAndValidation(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SeedUsersFilterFixture(t, e)
	tests := []struct {
		query     string
		wantNames []string
	}{
		{query: "", wantNames: []string{"admin", "disabled", "hidden", "raluca", "viewer"}},
		{query: "?isHidden=true", wantNames: []string{"admin", "hidden", "raluca", "viewer"}},
		{query: "?isHidden=false", wantNames: []string{"disabled"}},
		{query: "?isDisabled=true", wantNames: []string{"disabled"}},
		{query: "?isDisabled=false", wantNames: []string{"admin", "hidden", "raluca", "viewer"}},
		{query: "?isHidden=true&isDisabled=true", wantNames: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			users, _ := p17UsersList(t, e, "/Users"+tt.query, e.adminTok)
			if got := p17UserNames(users); strings.Join(got, ",") != strings.Join(tt.wantNames, ",") {
				t.Fatalf("Users%s names = %v, want %v", tt.query, got, tt.wantNames)
			}
		})
	}

	rec := e.do(http.MethodGet, "/Users?isHidden=abc", e.adminTok, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /Users?isHidden=abc = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
	var problem struct {
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode validation problem: %v body=%s", err, rec.Body.String())
	}
	if got := problem.Errors["isHidden"]; len(got) != 1 || got[0] != "The value 'abc' is not valid." {
		t.Fatalf("isHidden validation errors = %v, want the official message", got)
	}
}

func TestP17UsersNonAdminListMatchesOfficialAndProtectsSecrets(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SeedUsersFilterFixture(t, e)
	const anilistToken = "p17-secret-anilist-token"
	if err := e.st.SetUserAniListToken(e.viewer.ID, anilistToken); err != nil {
		t.Fatalf("set AniList token: %v", err)
	}
	viewerWithSecrets, err := e.st.GetUserByID(e.viewer.ID)
	if err != nil {
		t.Fatalf("reload viewer: %v", err)
	}

	users, raw := p17UsersList(t, e, "/Users", e.viewerTok)
	wantNames := []string{"admin", "disabled", "hidden", "raluca", "viewer"}
	if got := p17UserNames(users); strings.Join(got, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("non-admin Users names = %v, want official full list %v", got, wantNames)
	}
	for _, user := range users {
		if user.Policy.AuthenticationProviderId == "" || !user.Policy.EnableMediaPlayback {
			t.Fatalf("user %s did not receive the full safe policy DTO: %+v", user.Name, user.Policy)
		}
	}
	for _, secret := range []string{anilistToken, viewerWithSecrets.PasswordHash, "secret456", "password_hash", "anilist_token", "PasswordHash", "AniListToken"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("non-admin Users response exposed %q: %s", secret, raw)
		}
	}
}
