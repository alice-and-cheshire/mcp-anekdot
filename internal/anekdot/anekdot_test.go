package anekdot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// anekdotPageHTML is a page in the site's markup: a header block, then the jokes. The texts are made up.
func anekdotPageHTML(jokes ...string) string {
	var b strings.Builder
	b.WriteString(`<html><body><div class="topicbox"><div> <h1>Поиск</h1> </div></div>`)
	for i, j := range jokes {
		fmt.Fprintf(&b, `<div class="topicbox" id="%d" data-id="%d" data-t="j"><p class="title"><a href="/an/x.html#%d">01.01.2020</a></p>`+
			`<div class="text">%s</div><div class="votingbox"><div class="rates" data-r="2;204;103;101"></div></div></div>`, i, i, i, j)
	}
	b.WriteString(`</body></html>`)
	return b.String()
}

func testAnekdot(t *testing.T, h http.HandlerFunc) *Service {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Service{HTTP: srv.Client(), URL: srv.URL, Timeout: 2 * time.Second}
}

func TestParseAnekdots(t *testing.T) {
	page := `<html><body>
		<div class="topicbox"><div><h1>Случайные анекдоты</h1></div></div>
		<div class="topicbox" data-t="j"><div class="text">Звонит <span class="x">кот</span> коту.<br>- Алло!<br />
			- &quot;Мяу&quot;, -   отвечает.</div></div>
		<div class="topicbox" data-t="o"><div class="text">Это длинная история, а не анекдот.</div></div>
		<div class="topicbox" data-t="j"><p class="title">без текста</p></div>
		<div class="topicbox wide" data-t="j"><div class="wrap"><div class="text">Вложенный текст.</div></div></div>
	</body></html>`
	got, err := parseAnekdots(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Звонит кот коту.\n- Алло!\n- \"Мяу\", - отвечает.", "Вложенный текст."}
	if !slices.Equal(got, want) {
		t.Fatalf("parsed %q", got)
	}
}

// Links and overly long jokes are not read aloud; numbers stay as they are (the voice client
// normalises text before speech).
func TestReadableJokes(t *testing.T) {
	page := anekdotPageHTML(
		"Смотри на http://example.ru/kot",
		"Заходи на WWW.example.ru",
		strings.Repeat("очень долго ", maxLen/12+1),
		"В 5 утра кот встал.",
	)
	got, err := parseAnekdots(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"В 5 утра кот встал."}) {
		t.Fatalf("parsed %q", got)
	}
}

func TestAnekdotSearchRequest(t *testing.T) {
	var q atomic.Pointer[http.Request]
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		q.Store(r)
		_, _ = w.Write([]byte(anekdotPageHTML("Анекдот.")))
	})
	if _, err := a.Tell(context.Background(), " Тёща "); err != nil {
		t.Fatal(err)
	}
	r := q.Load()
	if r.URL.Path != "/search/" {
		t.Fatalf("path %q", r.URL.Path)
	}
	p := r.URL.Query()
	page, _ := strconv.Atoi(p.Get("page"))
	if p.Get("query") != "Тёща" || p.Get("ch[j]") != "on" || p.Get("mode") != "all" ||
		p.Get("max_len") != strconv.Itoa(maxLen) || p.Get("order") != "3" || page < 1 || page > maxPages {
		t.Fatalf("parameters %v", p)
	}
	if r.Header.Get("User-Agent") != userAgent {
		t.Fatalf("User-Agent %q", r.Header.Get("User-Agent"))
	}
}

func TestAnekdotWithoutTopicIsRandom(t *testing.T) {
	var path atomic.Value
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		_, _ = w.Write([]byte(anekdotPageHTML("Случайный.")))
	})
	got, err := a.Tell(context.Background(), "  ")
	if err != nil || got != "Случайный." {
		t.Fatalf("%q, %v", got, err)
	}
	if path.Load() != "/random/anekdot/" {
		t.Fatalf("path %v", path.Load())
	}
}

// "Another joke" does not repeat itself or go to the site until the page has been told.
func TestAnekdotNoRepeatsAndNoExtraRequests(t *testing.T) {
	var hits atomic.Int32
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(anekdotPageHTML("Первый.", "Второй.", "Третий.")))
	})
	ctx := context.Background()
	seen := map[string]bool{}
	for _, topic := range []string{"кот", "КОТ", " кот "} {
		got, err := a.Tell(ctx, topic)
		if err != nil {
			t.Fatal(err)
		}
		if seen[got] {
			t.Fatalf("repeated %q", got)
		}
		seen[got] = true
	}
	if hits.Load() != 1 {
		t.Fatalf("%d requests to the site for one topic", hits.Load())
	}
	// The page has been told and came again: a repeat is better than a refusal.
	if got, err := a.Tell(ctx, "кот"); err != nil || !seen[got] {
		t.Fatalf("%q, %v", got, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("%d requests to the site", hits.Load())
	}
}

// The next page brings new jokes: those told from the first one are not repeated.
func TestAnekdotSkipsToldOnNextPage(t *testing.T) {
	var hits atomic.Int32
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			_, _ = w.Write([]byte(anekdotPageHTML("Старый.")))
			return
		}
		_, _ = w.Write([]byte(anekdotPageHTML("Старый.", "Новый.")))
	})
	ctx := context.Background()
	if got, _ := a.Tell(ctx, "кот"); got != "Старый." {
		t.Fatalf("first %q", got)
	}
	if got, _ := a.Tell(ctx, "кот"); got != "Новый." {
		t.Fatalf("second %q", got)
	}
}

// A rare topic: the random page is empty, the first one has jokes.
func TestAnekdotRareTopicUsesFirstPage(t *testing.T) {
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			_, _ = w.Write([]byte(anekdotPageHTML()))
			return
		}
		_, _ = w.Write([]byte(anekdotPageHTML("Редкий.")))
	})
	for range 12 { // the page is random: try several
		a.stock, a.told = nil, nil
		if got, err := a.Tell(context.Background(), "кардиохирург"); err != nil || got != "Редкий." {
			t.Fatalf("%q, %v", got, err)
		}
	}
}

// A real case measured on 2026-11-06: the site stalled in the middle of an answer. The second
// attempt succeeds, and the person waits for one short timeout rather than twenty-five seconds.
func TestAnekdotStalledSiteRetries(t *testing.T) {
	var hits atomic.Int32
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(anekdotPageHTML("Со второй попытки.")))
	})
	a.Timeout = 100 * time.Millisecond
	started := time.Now()
	got, err := a.Tell(context.Background(), "кот")
	if err != nil || got != "Со второй попытки." {
		t.Fatalf("%q, %v", got, err)
	}
	if d := time.Since(started); d > time.Second {
		t.Fatalf("waited %v", d)
	}
}

func TestAnekdotSiteDownIsSaidPlainly(t *testing.T) {
	var hits atomic.Int32
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "сломалось", http.StatusBadGateway)
	})
	res := a.Run(context.Background(), Args{Topic: "кот"})
	if res.Ok || res.Text != "" || !strings.Contains(res.Error, "не отвечает") {
		t.Fatalf("result %+v", res)
	}
	if hits.Load() != 2 {
		t.Fatalf("%d attempts", hits.Load())
	}
}

func TestAnekdotNothingFound(t *testing.T) {
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(anekdotPageHTML()))
	})
	_, err := a.Tell(context.Background(), "ыыыщщщ")
	if !errors.Is(err, errNoJokes) {
		t.Fatalf("error %v", err)
	}
	if res := a.Run(context.Background(), Args{Topic: "ыыыщщщ"}); res.Ok || !strings.Contains(res.Error, "не нашлось") {
		t.Fatalf("result %+v", res)
	}
}

// Two words never met in one joke: one of them will do. A single word has nothing else to try.
func TestAnekdotTwoWordsFallBackToAny(t *testing.T) {
	var modes atomic.Value
	modes.Store([]string{})
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		mode := r.URL.Query().Get("mode")
		modes.Store(append(modes.Load().([]string), mode))
		if mode == "any" {
			_, _ = w.Write([]byte(anekdotPageHTML("Про одно из двух.")))
			return
		}
		_, _ = w.Write([]byte(anekdotPageHTML()))
	})
	got, err := a.Tell(context.Background(), "сисадмин пиво")
	if err != nil || got != "Про одно из двух." {
		t.Fatalf("%q, %v", got, err)
	}
	if m := modes.Load().([]string); m[len(m)-1] != "any" {
		t.Fatalf("modes %v", m)
	}
}

// Memory does not grow with the number of topics.
func TestAnekdotStockIsBounded(t *testing.T) {
	a := testAnekdot(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(anekdotPageHTML("Первый.", "Второй.")))
	})
	for i := range maxTopics * 2 {
		if _, err := a.Tell(context.Background(), fmt.Sprintf("тема %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(a.stock); n > maxTopics {
		t.Fatalf("%d topics in stock", n)
	}
}

// The real site: its markup changes without notice. Run: ANEKDOT_LIVE=1 go test ./internal/anekdot -run AnekdotLive -v.
func TestAnekdotLive(t *testing.T) {
	if os.Getenv("ANEKDOT_LIVE") == "" {
		t.Skip("ANEKDOT_LIVE is not set")
	}
	a := &Service{Timeout: 15 * time.Second}
	for _, topic := range []string{"кот", "программисты", "тёща", "сисадмин пиво", ""} {
		text, err := a.Tell(context.Background(), topic)
		if err != nil {
			t.Errorf("topic %q: %v", topic, err)
			continue
		}
		n := len([]rune(text))
		if n == 0 || n > maxLen*2 || strings.Contains(text, "<") {
			t.Errorf("topic %q: %d characters", topic, n)
		}
		t.Logf("topic %q: %d characters, %d lines, %d in stock", topic, n, strings.Count(text, "\n")+1, len(a.stock[strings.ReplaceAll(strings.ToLower(topic), "ё", "е")]))
	}
}
