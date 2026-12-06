// Package anekdot is the anekdot tool: a Russian joke on a topic from anekdot.ru. The site has no
// API, so its search page is parsed. The search understands Russian word forms itself ("кот" and
// "котов", "тёща" and "теща"), limits the length with max_len and returns the best jokes first.
//
// The site answers in 0.3-3 s but sometimes stalls in the middle of an answer: measurements on
// 2026-11-06 saw 19 s and a cut-off at 25 s. A person at a speaker will not wait that long, so the
// timeout is short, with one retry. A page brings twenty jokes at once: they stay in stock, and
// "another joke" needs neither the site nor repeats.
//
// The tool's description, argument docs and answers are in Russian: they are the contract with a
// Russian-speaking voice assistant, and the model reads them as they are. Joke texts keep their
// digits: a voice client normalises text before speech.
package anekdot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

const (
	// ToolName is the tool's name as the model sees it.
	ToolName       = "anekdot"
	defaultSite    = "https://www.anekdot.ru"
	userAgent      = "mcp-anekdot/1.0"
	requestTimeout = 5 * time.Second
	maxBody        = 2 << 20

	// maxLen caps the length: in measurements the search returned up to 350 characters with it,
	// up to 30 s of speech. Nobody listens to a longer joke aloud.
	maxLen = 600
	// maxPages: a random one of the first pages by total rating, so about a hundred of the best
	// jokes of a topic rather than the same twenty.
	maxPages = 5
	// maxTopics topics are kept in stock; beyond that the stock is reset as a whole, and what has
	// been told is forgotten with it.
	maxTopics = 64
)

var errNoJokes = errors.New("анекдотов не нашлось")

// Service is the joke stock and the site client. Zero fields are filled on first use.
type Service struct {
	HTTP    *http.Client
	Log     *slog.Logger
	URL     string        // site root; empty means anekdot.ru
	Timeout time.Duration // per request; 0 means requestTimeout

	mu    sync.Mutex
	stock map[string][]string // topic → not yet told
	told  map[string]bool     // already told: the page is random and may come again
}

// Args is the model's request.
type Args struct {
	Topic string `json:"topic,omitempty" jsonschema:"Одно-два главных слова темы: кот, программист, Штирлиц. Пусто: случайный анекдот."`
}

// Result is the answer to the model.
type Result struct {
	Ok    bool   `json:"ok"`
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
}

// Description is what the model reads about the tool (the schemas come from Args and Result).
const Description = "Анекдот с anekdot.ru: «расскажи анекдот про котов» — topic «кот», без темы — случайный. " +
	"Прочитай text дословно и целиком, без вступлений и пояснений, не пересказывай и не исправляй. " +
	"«Ещё анекдот» — снова этот инструмент с той же темой, повторов не будет. " +
	"Если ok=false, скажи об этом словами из error и анекдотов не сочиняй."

// Run executes the model's request: a joke or an error the model understands, never a Go error.
func (a *Service) Run(ctx context.Context, args Args) Result {
	topic := args.Topic
	text, err := a.Tell(ctx, topic)
	switch {
	case err == nil:
		return Result{Ok: true, Text: text}
	case errors.Is(err, errNoJokes):
		return Result{Error: "на эту тему анекдотов не нашлось"}
	}
	if a.Log != nil {
		a.Log.Warn("anekdot: site did not respond", "topic", topic, "err", err)
	}
	return Result{Error: "сайт с анекдотами не отвечает"}
}

// Tell returns a joke on the topic; an empty topic means a random one.
func (a *Service) Tell(ctx context.Context, topic string) (string, error) {
	topic = strings.TrimSpace(topic)
	key := fold(topic)
	if text, ok := a.fromStock(key); ok {
		return text, nil
	}
	jokes, err := a.fetch(ctx, topic)
	if err != nil {
		return "", err
	}
	return a.restock(key, jokes)
}

func (a *Service) fromStock(key string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	jokes := a.stock[key]
	if len(jokes) == 0 {
		return "", false
	}
	a.stock[key] = jokes[1:]
	a.told[jokes[0]] = true
	return jokes[0], true
}

// restock puts a fresh page into the stock and returns its first joke. If all of it has been told,
// a repeat is better than a refusal.
func (a *Service) restock(key string, jokes []string) (string, error) {
	if len(jokes) == 0 {
		return "", errNoJokes
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stock == nil || len(a.stock) >= maxTopics {
		a.stock, a.told = map[string][]string{}, map[string]bool{}
	}
	fresh := slices.DeleteFunc(slices.Clone(jokes), func(j string) bool { return a.told[j] })
	if len(fresh) == 0 {
		fresh = jokes
	}
	rand.Shuffle(len(fresh), func(i, j int) { fresh[i], fresh[j] = fresh[j], fresh[i] })
	a.stock[key] = fresh[1:]
	a.told[fresh[0]] = true
	return fresh[0], nil
}

// fetch returns a page of jokes. A rare topic does not reach the random page, and a stalled request
// often succeeds on the second attempt, so there is one fallback: the first page.
func (a *Service) fetch(ctx context.Context, topic string) ([]string, error) {
	if topic == "" {
		return a.page(ctx, "/random/anekdot/")
	}
	page := 1 + rand.IntN(maxPages)
	jokes, err := a.search(ctx, topic, "all", page)
	if err != nil || (len(jokes) == 0 && page != 1) {
		jokes, err = a.search(ctx, topic, "all", 1)
	}
	// Two words may never meet in one joke: then any of them will do.
	if err == nil && len(jokes) == 0 && strings.Contains(topic, " ") {
		jokes, err = a.search(ctx, topic, "any", 1)
	}
	return jokes, err
}

func (a *Service) search(ctx context.Context, topic, mode string, page int) ([]string, error) {
	q := url.Values{
		"query":   {topic},
		"ch[j]":   {"on"}, // jokes only: no stories, poems or phrases
		"mode":    {mode},
		"xcnt":    {"20"},
		"max_len": {strconv.Itoa(maxLen)},
		"order":   {"3"}, // by total rating
		"page":    {strconv.Itoa(page)},
	}
	return a.page(ctx, "/search/?"+q.Encode())
}

func (a *Service) page(ctx context.Context, path string) ([]string, error) {
	timeout := a.Timeout
	if timeout == 0 {
		timeout = requestTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	site := a.URL
	if site == "" {
		site = defaultSite
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, site+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	client := a.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return parseAnekdots(io.LimitReader(resp.Body, maxBody))
}

// parseAnekdots returns the jokes of a page: topicbox blocks with data-t="j", the text in div.text.
// Those that do not read well aloud are skipped.
func parseAnekdots(r io.Reader) ([]string, error) {
	doc, err := html.Parse(r)
	if err != nil {
		return nil, err
	}
	var jokes []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "div" && hasClass(n, "topicbox") && attr(n, "data-t") == "j" {
			if box := findText(n); box != nil {
				if text := readableJoke(box); text != "" {
					jokes = append(jokes, text)
				}
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return jokes, nil
}

// readableJoke returns the joke text for reading aloud, or "" when it does not suit: a link means
// nothing aloud, and an overly long joke is not listened to.
func readableJoke(box *html.Node) string {
	var b strings.Builder
	var collect func(*html.Node)
	collect = func(n *html.Node) {
		switch {
		case n.Type == html.TextNode:
			b.WriteString(n.Data)
		case n.Type == html.ElementNode && n.Data == "br":
			b.WriteByte('\n')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c)
		}
	}
	collect(box)
	var lines []string
	for line := range strings.SplitSeq(b.String(), "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			lines = append(lines, line)
		}
	}
	text := strings.Join(lines, "\n")
	lower := strings.ToLower(text)
	if len([]rune(text)) > maxLen || strings.Contains(lower, "http") || strings.Contains(lower, "www.") {
		return ""
	}
	return text
}

// fold makes a stock key: lower case, with ё as е, so "Ёжик" and "ежик" are one topic.
func fold(s string) string {
	return strings.ReplaceAll(strings.ToLower(s), "ё", "е")
}

func findText(n *html.Node) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == "div" && hasClass(c, "text") {
			return c
		}
		if found := findText(c); found != nil {
			return found
		}
	}
	return nil
}

func hasClass(n *html.Node, class string) bool {
	return slices.Contains(strings.Fields(attr(n, "class")), class)
}

func attr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}
