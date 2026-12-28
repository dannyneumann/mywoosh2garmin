package main

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/chromedp"

	"mywhoosh2garmin/internal/syncer"
)

// chromePath finds a local Chrome/Chromium. In CI (REQUIRE_BROWSER=1) a
// missing browser fails the test instead of skipping it.
func chromePath(t *testing.T) string {
	t.Helper()
	candidates := []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"}
	if runtime.GOOS == "darwin" {
		candidates = append([]string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}, candidates...)
	}
	for _, c := range candidates {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	if os.Getenv("REQUIRE_BROWSER") != "" {
		t.Fatal("no Chrome/Chromium found but REQUIRE_BROWSER is set")
	}
	t.Skip("no Chrome/Chromium found; set REQUIRE_BROWSER=1 to make this fatal")
	return ""
}

func TestDashboardInBrowser(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test skipped in -short mode")
	}
	path := chromePath(t)

	e := newTestEnv(t, "")
	e.history.Add(syncer.Entry{ActivityID: "a1", ActivityName: "Alpe du Zwift", ActivityDate: time.Now().Add(-time.Hour), Result: syncer.ResultUploaded})
	e.history.Add(syncer.Entry{ActivityID: "a2", ActivityName: "Broken Ride", Result: syncer.ResultError, Message: "Upload: HTTP 500"})
	e.history.Add(syncer.Entry{Result: syncer.ResultError, Message: "Garmin: Login erforderlich"})

	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(path), chromedp.WindowSize(1200, 900))
	if os.Getuid() == 0 || os.Getenv("CI") != "" {
		opts = append(opts, chromedp.NoSandbox) // CI runners often block Chrome's sandbox
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	defer cancelAlloc()
	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	ctx, cancelTimeout := context.WithTimeout(ctx, 45*time.Second)
	defer cancelTimeout()

	text := func(sel string) string {
		t.Helper()
		var s string
		if err := chromedp.Run(ctx, chromedp.Text(sel, &s, chromedp.ByQuery)); err != nil {
			t.Fatalf("text %s: %v", sel, err)
		}
		return strings.TrimSpace(s)
	}
	waitText := func(sel, want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			var s string
			chromedp.Run(ctx, chromedp.Text(sel, &s, chromedp.ByQuery, chromedp.AtLeast(0)))
			if strings.Contains(s, want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: want %q, have %q", sel, want, s)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	countRows := func() int {
		var nodes []*cdp.Node
		chromedp.Run(ctx, chromedp.Nodes("#history-body tr", &nodes, chromedp.ByQueryAll))
		return len(nodes)
	}

	// 1. Initial render: statuses, run card, history.
	e.backend.garminMFA = true // the Garmin login below asks for a code
	if err := chromedp.Run(ctx, chromedp.Navigate(e.srv.URL+"/")); err != nil {
		t.Fatal(err)
	}
	waitText("#card-mywhoosh [data-role=pill]", "Verbunden")
	waitText("#card-mywhoosh [data-role=account]", "rider@example.com")
	waitText("#card-garmin [data-role=pill]", "Login erforderlich")
	waitText("#card-run [data-role=pill]", "Läuft")
	if got := text("#sync-btn"); got != "Sync läuft …" {
		t.Fatalf("sync button while running: %q", got)
	}
	waitText("#history-body", "Alpe du Zwift")
	if n := countRows(); n != 3 {
		t.Fatalf("history rows = %d, want 3", n)
	}
	waitText("#history-body tr.is-error", "Garmin: Login erforderlich")
	waitText("#subtitle", "Version")

	// 2. Error filter.
	if err := chromedp.Run(ctx, chromedp.Click("#only-errors", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if n := countRows(); n != 2 {
		t.Fatalf("error rows = %d, want 2", n)
	}
	waitText("#history-body", "Upload: HTTP 500")
	chromedp.Run(ctx, chromedp.Click("#only-errors", chromedp.ByQuery))

	// 3. Garmin login: validation, wrong password, MFA code (wrong, then right).
	form := "#card-garmin form"
	if err := chromedp.Run(ctx, chromedp.Click(form+" button", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	waitText(form+" .form-error", "Bitte E-Mail und Passwort eingeben")
	if err := chromedp.Run(ctx,
		chromedp.SendKeys(form+" input[name=email]", "g@example.com", chromedp.ByQuery),
		chromedp.SendKeys(form+" input[name=password]", "wrong", chromedp.ByQuery),
		chromedp.Click(form+" button", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	waitText(form+" .form-error", "check credentials")
	if err := chromedp.Run(ctx,
		chromedp.SetValue(form+" input[name=password]", testPassword, chromedp.ByQuery),
		chromedp.Click(form+" button", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	waitText("#card-garmin [data-role=pill]", "Code erforderlich")
	mfa := "#card-garmin form.mfa"
	waitText(mfa+" p.small", "Bestätigungscode")
	if err := chromedp.Run(ctx,
		chromedp.SendKeys(mfa+" input[name=code]", "000000", chromedp.ByQuery),
		chromedp.Click(mfa+" button[type=submit]", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	waitText(mfa+" .form-error", "Code abgelehnt")
	if err := chromedp.Run(ctx,
		chromedp.SendKeys(mfa+" input[name=code]", "123456", chromedp.ByQuery),
		chromedp.Click(mfa+" button[type=submit]", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	waitText("#card-garmin [data-role=pill]", "Verbunden")

	// 4. Finish the running sync, then start one manually.
	close(e.release)
	waitText("#sync-btn", "Jetzt syncen")
	waitText("#card-run [data-role=pill]", "OK")
	waitText("#last-result", "0 hochgeladen")
	if err := chromedp.Run(ctx, chromedp.Click("#sync-btn", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	waitText("#sync-btn", "Jetzt syncen")
	waitText("#next-run", "in 1 Stunde")
	waitText("#interval", "alle 1 Std., letzte 10 Tage")

	// 5. Logout (confirm dialog accepted).
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`window.confirm = () => true`, nil),
		chromedp.Click("#card-garmin [data-role=logout]", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	waitText("#conn-error", "") // no connection error shown
	if len(e.backend.logouts) != 1 || e.backend.logouts[0] != "garmin" {
		t.Fatalf("logouts %v", e.backend.logouts)
	}

	// 6. Service unreachable → visible error.
	e.srv.Close()
	waitText("#conn-error", "Dienst nicht erreichbar")
}
