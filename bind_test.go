package main

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func (r *deviceRig) post(form url.Values, remote string) *httptest.ResponseRecorder {
	r.t.Helper()
	request := httptest.NewRequest(http.MethodPost, "https://"+deviceTestHost+"/bind", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if remote != "" {
		request.RemoteAddr = remote
	}
	return r.do(request)
}

func bindForm(device, check, code string) url.Values {
	return url.Values{"device": {device}, "check": {check}, "code": {code}}
}

func (r *deviceRig) expectPage(response *httptest.ResponseRecorder, status int, want ...string) {
	r.t.Helper()
	header, body := response.Header(), response.Body.String()
	if response.Code != status {
		r.t.Fatalf("status %d, want %d: %s", response.Code, status, body)
	}
	policy := header.Get("Content-Security-Policy")
	hasCode := strings.Contains(body, `id="code"`)
	if strings.Count(body, "<script>") != strings.Count(body, `id="code"`) || strings.Count(body, "<script") != strings.Count(body, "<script>") {
		r.t.Fatal("the script belongs to the field for the code")
	}
	for element, directive := range map[string]string{"style": "style-src", "script": "script-src"} {
		_, text, _ := strings.Cut(body, "<"+element+">")
		text, _, _ = strings.Cut(text, "</"+element+">")
		hash := sha256.Sum256([]byte(text))
		if part := directive + " 'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) + "';"; (element == "style" || hasCode) && !strings.Contains(policy, part) {
			r.t.Fatalf("policy %q lacks %q", policy, part)
		}
	}
	for _, part := range []string{"default-src 'none'", "form-action 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(policy, part) {
			r.t.Fatalf("policy %q lacks %q", policy, part)
		}
	}
	if header.Get("Cache-Control") != "no-store" || header.Get("X-Content-Type-Options") != "nosniff" || header.Get("Referrer-Policy") != "no-referrer" || header.Get("Content-Type") != "text/html; charset=utf-8" {
		r.t.Fatalf("headers %v", header)
	}
	if strings.Contains(body, "src=") || strings.Contains(body, "http://") || strings.Contains(body, "https://") {
		r.t.Fatal("the page loads something")
	}
	// What the policy or the design does not allow.
	for _, text := range []string{"<style ", "style=", "/*", "<!--", "url(", "@import", "xmlns", "{{"} {
		if strings.Contains(body, text) {
			r.t.Fatalf("the page contains %q: %s", text, body)
		}
	}
	// Success and failure differ in more than the colour.
	failed, done := strings.Contains(body, `class="msg err"`), strings.Contains(body, `class="msg done"`)
	if failed != (status >= 400) || failed && done || strings.Count(body, "<style>") != 1 || strings.Count(body, `role="status"`) > 1 {
		r.t.Fatalf("notice of a page with status %d: %s", status, body)
	}
	for _, text := range want {
		if !strings.Contains(body, text) {
			r.t.Fatalf("page lacks %q: %s", text, body)
		}
	}
}

func TestBindingPage(t *testing.T) {
	tv, second := newTestTV(t, "P-384"), newTestTV(t, "P-256")
	var code string
	rig := newDeviceRig(t, nil, func(path string) { code = inviteTestAccount(t, path, "mum", time.Now(), time.Hour) })
	page := func(query string) *httptest.ResponseRecorder { return rig.get("/bind"+query, "") }
	accounts := func() []deviceBinding {
		t.Helper()
		database, err := loadDeviceDatabase(rig.path)
		if err != nil {
			t.Fatal(err)
		}
		return database.Accounts
	}
	empty := page("?d=" + tv.id)
	rig.expectPage(empty, http.StatusOK, `value="`+tv.id+`"`, "没有邀请码时，把这个设备编号发给管理员", "只有您自己正看着这台电视时才继续", `name="check"`, `name="code"`)
	if strings.Contains(empty.Body.String(), `class="msg`) {
		t.Fatal("a notice before anything happened")
	}
	for _, query := range []string{"", "?d=", "?d=" + tv.id[:42], "?d=" + tv.id + "A", "?d=%3Cscript%3E"} {
		rig.expectPage(page(query), http.StatusBadRequest, bindNoDevice)
	}

	// The TV is unknown until the code is used, then at once known.
	rig.expect(rig.get("/device/token", tv.login(rig.nonce())), http.StatusUnauthorized, unknownChallenge)
	rig.expectPage(rig.post(bindForm(tv.id, checkCode(second.id), code), ""), http.StatusForbidden, bindWrong)
	rig.expectPage(rig.post(bindForm(tv.id, checkCode(tv.id), "XXXX-XXXX-XXXX"), ""), http.StatusForbidden, bindWrong)
	if len(accounts()) != 0 {
		t.Fatal("a wrong form bound the TV")
	}
	rig.expectPage(rig.post(bindForm(tv.id, displayCheckCode(tv.id), strings.ToLower(code)), ""), http.StatusOK, "绑定成功", `class="msg done"`)
	token := rig.token(tv)
	rig.expectPage(rig.post(bindForm(second.id, checkCode(second.id), code), ""), http.StatusForbidden, bindWrong)

	// The same TV again: fine, and the code is used up.
	code = inviteTestAccount(t, rig.path, "mum", rig.now, time.Hour)
	rig.expectPage(rig.post(bindForm(tv.id, checkCode(tv.id), code), ""), http.StatusOK, "绑定成功", `class="msg done"`)

	// A double tap or a reload is not a failure and names nobody.
	wrong := rig.auth.guard.stats()["wrong_logins"]
	for range authMaxFailuresPerIP + 1 {
		response := rig.post(bindForm(tv.id, checkCode(tv.id), code), "")
		rig.expectPage(response, http.StatusOK, bindBound, `class="msg done"`)
		if strings.Contains(response.Body.String(), "mum") || strings.Contains(response.Body.String(), "<form") {
			t.Fatal(response.Body)
		}
	}
	if rig.auth.guard.stats()["wrong_logins"] != wrong {
		t.Fatal("a repeated form counted as a failure")
	}
	rig.expectPage(rig.post(bindForm(tv.id, checkCode(second.id), code), ""), http.StatusForbidden, bindWrong)

	// Bound to another account.
	other := inviteTestAccount(t, rig.path, "viewer", rig.now, time.Hour)
	rig.expectPage(rig.post(bindForm(tv.id, checkCode(tv.id), other), ""), http.StatusConflict, "已经绑定到另一个账号")
	rig.expectPage(rig.post(bindForm(second.id, checkCode(second.id), other), ""), http.StatusOK)
	if err := updateDeviceDatabase(rig.path, rig.now, false, func(d *deviceDatabase) error { d.remove("viewer"); return nil }); err != nil {
		t.Fatal(err)
	}

	// Another TV for the same account needs a confirmation, which keeps the
	// code; expiry applies to it as well.
	rig.now = rig.now.Add(time.Minute)
	code = inviteTestAccount(t, rig.path, "mum", rig.now, 5*time.Minute)
	form := bindForm(second.id, checkCode(second.id), code)
	rig.expectPage(rig.post(form, ""), http.StatusConflict, "账号“mum”已经绑定了另一台电视", `name="replace" value="yes"`, `value="`+code+`"`)
	rig.expect(rig.get("/hls/live.m3u8", "Bearer "+token), http.StatusOK, "")
	form.Set("replace", "yes")
	rig.now = rig.now.Add(5 * time.Minute)
	rig.expectPage(rig.post(form, ""), http.StatusForbidden, bindWrong)
	form.Set("code", inviteTestAccount(t, rig.path, "mum", rig.now, 5*time.Minute))
	rig.expectPage(rig.post(form, ""), http.StatusOK, "绑定成功", `class="msg done"`)
	if bound := accounts(); len(bound) != 1 || bound[0].Device != second.id {
		t.Fatalf("%+v", bound)
	}
	rig.expect(rig.get("/hls/live.m3u8", "Bearer "+token), http.StatusUnauthorized, invalidChallenge)
	rig.token(second)
}

func TestBindingPageLimits(t *testing.T) {
	tv := newTestTV(t, "P-384")
	var code string
	rig := newDeviceRig(t, nil, func(path string) { code = inviteTestAccount(t, path, "mum", time.Now(), time.Hour) })
	good := bindForm(tv.id, checkCode(tv.id), code)

	// What people type comes back escaped.
	evil := `"><script>alert(1)</script>`
	response := rig.post(bindForm(tv.id, evil, evil), "198.51.100.7:1")
	rig.expectPage(response, http.StatusForbidden, "&lt;script&gt;")
	for range authMaxFailuresPerIP - 1 {
		rig.expectPage(rig.post(bindForm(tv.id, "000000", ""), "198.51.100.7:1"), http.StatusForbidden)
	}
	response = rig.post(good, "198.51.100.7:1")
	rig.expectPage(response, http.StatusTooManyRequests, "尝试次数太多")
	if response.Header().Get("Retry-After") == "" || rig.auth.guard.stats()["wrong_logins"] != authMaxFailuresPerIP || rig.auth.guard.stats()["rate_limited"] != 1 {
		t.Fatalf("%v %v", response.Header(), rig.auth.guard.stats())
	}

	form := bindForm(tv.id, checkCode(tv.id), code)
	form.Set("padding", strings.Repeat("x", bindMaxBody))
	rig.expectPage(rig.post(form, ""), http.StatusRequestEntityTooLarge)
	request := httptest.NewRequest(http.MethodPost, "https://"+deviceTestHost+"/bind", strings.NewReader(good.Encode()))
	request.Header.Set("Content-Type", "text/plain")
	rig.expectPage(rig.do(request), http.StatusUnsupportedMediaType)
	// Only the body counts, so that codes do not end up in addresses.
	request = httptest.NewRequest(http.MethodPost, "https://"+deviceTestHost+"/bind?"+good.Encode(), nil)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rig.expectPage(rig.do(request), http.StatusBadRequest)
	rig.expect(rig.do(httptest.NewRequest(http.MethodPut, "https://"+deviceTestHost+"/bind", nil)), http.StatusMethodNotAllowed, "")

	// Neither a busy nor a broken file uses up the code.
	unlock, err := lockFile(rig.path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	response = rig.post(good, "")
	unlock()
	rig.expectPage(response, http.StatusServiceUnavailable, "稍后重试")
	body, _ := os.ReadFile(rig.path)
	if err := os.WriteFile(rig.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	rig.expectPage(rig.post(good, ""), http.StatusServiceUnavailable, "稍后重试") // before the server noticed
	rig.now = rig.now.Add(time.Second)
	rig.expectPage(rig.post(good, ""), http.StatusServiceUnavailable, "稍后重试")
	if err := os.WriteFile(rig.path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	rig.now = rig.now.Add(authRateWindow)
	rig.expectPage(rig.post(good, "198.51.100.7:1"), http.StatusOK, "绑定成功", `class="msg done"`) // the limit lasts a minute
	if len(rig.reached) != 0 {
		t.Fatalf("reached the relay: %v", rig.reached)
	}
}

// The check code must be read off the TV, so no other page may supply it.
func TestBindingPageForeignForm(t *testing.T) {
	tv := newTestTV(t, "P-384")
	var code string
	rig := newDeviceRig(t, nil, func(path string) { code = inviteTestAccount(t, path, "mum", time.Now(), time.Hour) })
	post := func(site, code string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "https://"+deviceTestHost+"/bind", strings.NewReader(bindForm(tv.id, checkCode(tv.id), code).Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if site != "" {
			request.Header.Set("Sec-Fetch-Site", site)
		}
		return rig.do(request)
	}
	for range authMaxFailuresPerIP + 1 { // costs the visitor no attempts
		for _, site := range []string{"cross-site", "same-site"} {
			response := post(site, code)
			rig.expectPage(response, http.StatusForbidden, bindNoDevice)
			if strings.Contains(response.Body.String(), "<form") {
				t.Fatal(response.Body)
			}
		}
	}
	for _, site := range []string{"", "same-origin", "none"} {
		response := post(site, "")
		rig.expectPage(response, http.StatusForbidden, bindWrong, `name="check"`)
		if strings.Contains(response.Body.String(), checkCode(tv.id)) {
			t.Fatal("the form shows the check code")
		}
	}
	rig.expectPage(post("same-origin", code), http.StatusOK, "绑定成功", `class="msg done"`)
}

func TestBindingPageFullTable(t *testing.T) {
	tv := newTestTV(t, "P-384")
	rig := newDeviceRig(t, nil, func(path string) { inviteTestAccount(t, path, "mum", time.Now(), time.Hour) })
	failures := rig.auth.devices.failures
	for i := range authMaxIPEntries {
		failures[strconv.Itoa(i)] = &authIPBudget{started: rig.now.Add(time.Duration(i-authMaxIPEntries) * time.Millisecond), failures: 1}
	}
	failures["0"].pending = 1 // the oldest, but in use
	form := bindForm(tv.id, "000000", "")
	rig.expectPage(rig.post(form, "203.0.113.9:1"), http.StatusForbidden, bindWrong)
	if len(failures) != authMaxIPEntries || failures["0"] == nil || failures["1"] != nil || failures["2"] == nil {
		t.Fatalf("%d entries; the oldest idle one must go", len(failures))
	}
	// An address that is already known pushes nobody out.
	rig.expectPage(rig.post(form, "203.0.113.9:1"), http.StatusForbidden, bindWrong)
	if failures["2"] == nil {
		t.Fatal("a known address made room")
	}
}

func TestBindingPageLimitsWriteFailures(t *testing.T) {
	tv := newTestTV(t, "P-384")
	var code string
	rig := newDeviceRig(t, nil, func(path string) { code = inviteTestAccount(t, path, "mum", time.Now(), time.Hour) })
	_ = os.Remove(rig.path + ".lock")
	if err := os.Mkdir(rig.path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	form := bindForm(tv.id, checkCode(tv.id), code)
	for range authMaxFailuresPerIP {
		rig.expectPage(rig.post(form, "198.51.100.1:1"), http.StatusServiceUnavailable, bindBusy)
	}
	rig.expectPage(rig.post(form, "198.51.100.1:1"), http.StatusTooManyRequests, "尝试次数太多")
}

// Browsers hash the style and the script with LF, whatever the checkout had.
func TestBindingPageWindowsCheckout(t *testing.T) {
	unix := strings.ReplaceAll(bindSource, "\r\n", "\n")
	_, want := parseBindPage(unix)
	page, policy := parseBindPage(strings.ReplaceAll(unix, "\n", "\r\n"))
	var body strings.Builder
	if err := page.Execute(&body, bindPage{Device: "x"}); err != nil {
		t.Fatal(err)
	}
	if policy != want || strings.Contains(body.String(), "\r") {
		t.Fatalf("%s, want %s", policy, want)
	}
}
