package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"html/template"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const bindMaxBody = 1 << 10

//go:embed bind.html
var bindSource string

var bindTemplate, bindPolicy = parseBindPage(bindSource)

// parseBindPage returns the page and its content security policy, which allows
// nothing but the style and the script of the page. The script only writes the
// invitation code as it was printed; the form works without it. A Windows
// checkout may have CRLF line ends, but browsers hash both with LF.
func parseBindPage(source string) (*template.Template, string) {
	source = strings.ReplaceAll(source, "\r\n", "\n")
	hash := func(element string) string {
		_, text, _ := strings.Cut(source, "<"+element+">")
		text, _, _ = strings.Cut(text, "</"+element+">")
		sum := sha256.Sum256([]byte(text))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	return template.Must(template.New("bind").Parse(source)),
		"default-src 'none'; style-src " + hash("style") + "; script-src " + hash("script") + "; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
}

// bindPage is the form unless Done or Replace is set. Without a device there
// is only the message. The form never shows Check: people must read it off the
// TV, and a foreign page could have sent it.
type bindPage struct {
	Message             string
	Device, Check, Code string
	Replace             string // account whose TV would be replaced
	Done                bool
}

func writeBindPage(w http.ResponseWriter, status, retry int, page bindPage) {
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", bindPolicy)
	if retry > 0 {
		header.Set("Retry-After", strconv.Itoa(retry))
	}
	w.WriteHeader(status)
	if err := bindTemplate.Execute(w, page); err != nil {
		log.Printf("binding page: %v", err)
	}
}

const (
	bindWrong    = "核对码或邀请码不对，也可能是邀请码已过期或已用过。请检查后再试。"
	bindBusy     = "服务器暂时无法处理，请稍后重试。邀请码没有用掉。"
	bindBound    = "这台电视已经绑定，可以关闭这个页面了。如果电视仍不能播放，请联系管理员。"
	bindNoDevice = "链接不完整或已损坏。请重新扫描电视上的二维码。"
)

var errAlreadyBound = errors.New("this TV is already bound")

// makeRoom forgets the oldest idle addresses if a new one does not fit, so that
// a large network cannot keep everybody else from binding. Unlike passwords,
// invitation codes cannot be guessed even without this limit.
func (b authBudgets) makeRoom(ip string) {
	for b[ip] == nil && len(b) >= authMaxIPEntries {
		oldest := ""
		for key, item := range b {
			if item.pending == 0 && (oldest == "" || item.started.Before(b[oldest].started)) {
				oldest = key
			}
		}
		if oldest == "" {
			return
		}
		delete(b, oldest)
	}
}

func (d *deviceLogin) serveBind(w http.ResponseWriter, request *http.Request, state devicesState, ip string, now time.Time) {
	var form url.Values
	switch request.Method {
	case http.MethodGet, http.MethodHead:
		form = url.Values{"device": {request.URL.Query().Get("d")}}
	case http.MethodPost:
		// The Origin header is "null" because of our referrer policy. Old
		// browsers do not send this one.
		if site := request.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			writeBindPage(w, http.StatusForbidden, 0, bindPage{Message: bindNoDevice})
			return
		}
		if kind, _, _ := mime.ParseMediaType(request.Header.Get("Content-Type")); kind != "application/x-www-form-urlencoded" {
			writeBindPage(w, http.StatusUnsupportedMediaType, 0, bindPage{Message: bindNoDevice})
			return
		}
		request.Body = http.MaxBytesReader(w, request.Body, bindMaxBody)
		if err := request.ParseForm(); err != nil {
			status := http.StatusBadRequest
			if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			writeBindPage(w, status, 0, bindPage{Message: bindNoDevice})
			return
		}
		form = request.PostForm
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		deviceFailure(w, http.StatusMethodNotAllowed, 0, "method not allowed")
		return
	}
	page := bindPage{Device: form.Get("device"), Check: form.Get("check"), Code: form.Get("code")}
	if !validDeviceID(page.Device) {
		writeBindPage(w, http.StatusBadRequest, 0, bindPage{Message: bindNoDevice})
		return
	}
	if state == devicesBroken {
		page.Message = bindBusy
		writeBindPage(w, http.StatusServiceUnavailable, 5, page)
		return
	}
	if request.Method != http.MethodPost {
		writeBindPage(w, http.StatusOK, 0, page)
		return
	}
	d.mu.Lock()
	d.failures.makeRoom(ip)
	budget, retry := d.failures.reserve(ip, d.guard.isTrusted(ip, now), now)
	d.mu.Unlock()
	if budget == nil {
		d.guard.note(guardRateLimited, ip)
		page.Message = "尝试次数太多，请等一分钟再试。"
		writeBindPage(w, http.StatusTooManyRequests, retry, page)
		return
	}
	account, err := "", errInvitation
	if withoutSeparators.Replace(page.Check) == checkCode(page.Device) {
		err = updateDeviceDatabase(d.path, now, false, func(database *deviceDatabase) (err error) {
			account, err = database.redeem(page.Code, page.Device, form.Get("replace") == "yes", now)
			if errors.Is(err, errInvitation) && database.bound(page.Device) {
				return errAlreadyBound // a double tap or a reload
			}
			return err
		})
	}
	d.mu.Lock()
	budget.pending--
	switch {
	case err == nil:
		d.lastLoad = time.Time{} // the TV is already asking
	case errors.Is(err, errAlreadyBound), errors.Is(err, errAccountHasTV), errors.Is(err, errDeviceTaken):
	default: // also when the file cannot be changed, which is logged each time
		budget.failures++
	}
	d.mu.Unlock()
	switch {
	case err == nil:
		log.Print("TV login: a TV was bound on the binding page")
		page.Done, page.Message = true, "绑定成功。电视会在几秒内自动开始播放，可以关闭这个页面了。"
		writeBindPage(w, http.StatusOK, 0, page)
	case errors.Is(err, errAlreadyBound):
		page.Done, page.Message = true, bindBound
		writeBindPage(w, http.StatusOK, 0, page)
	case errors.Is(err, errInvitation):
		d.guard.note(guardWrongLogin, ip)
		page.Message = bindWrong
		writeBindPage(w, http.StatusForbidden, 0, page)
	case errors.Is(err, errAccountHasTV):
		page.Replace = account
		writeBindPage(w, http.StatusConflict, 0, page)
	case errors.Is(err, errDeviceTaken):
		page.Message = "这台电视已经绑定到另一个账号。请联系管理员先解除原来的绑定。邀请码没有用掉。"
		writeBindPage(w, http.StatusConflict, 0, page)
	default:
		log.Printf("TV login: binding failed: %v", err)
		page.Message = bindBusy
		writeBindPage(w, http.StatusServiceUnavailable, 5, page)
	}
}
