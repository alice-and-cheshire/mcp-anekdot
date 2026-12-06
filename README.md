# mcp-anekdot

An [MCP](https://modelcontextprotocol.io) server that tells Russian jokes (анекдоты) on a topic,
made for a voice assistant: "расскажи анекдот про котов" becomes one call, and "ещё анекдот"
another one without repeats.

Jokes come from [anekdot.ru](https://www.anekdot.ru) at the moment they are asked for; the site has
no API, so the server reads its search page (jokes only, at most 600 characters, best rated first,
a random one of the first five pages). A page brings twenty jokes: they stay in memory, so further
jokes on the same topic need no request and do not repeat. The site sometimes stalls, so each
request has a five-second timeout and one retry. Jokes with links are skipped.

The server came out of [Cheshire](https://github.com/alice-and-cheshire/cheshire), a voice
assistant for Yandex Station speakers, where it was a built-in integration. The joke texts belong
to anekdot.ru and its authors; nothing is stored beyond the process memory.

## Tool

One tool, `anekdot`. Its description, argument docs and answers are **in Russian**.

| Argument | Meaning |
|---|---|
| `topic` | one or two main words of the topic (`кот`, `программист`, `Штирлиц`); empty means a random joke |

The answer is `{ok, text, error}`. The description asks the model to read `text` word for word.
Numbers stay as digits: a voice client should normalise text before speech synthesis (Cheshire's
hub does). Failures (`ok: false`, `error` in Russian: nothing found, the site does not answer) are
answers, not protocol errors. The tool is read-only.

## Run

```sh
go run . -http :8090                  # Streamable HTTP on http://localhost:8090/mcp
go run .                              # stdio
```

`GET /healthz` answers `ok` without a token. With Docker:

```sh
docker build -t mcp-anekdot .
docker run --rm -p 8090:8090 mcp-anekdot -http :8090
```

`make test` runs gofmt, vet and the tests; `make image REGISTRY=registry.example.lan` builds a
linux/amd64 image and pushes it as `:latest` and `:<date>`.

## Configuration

Environment variables, none required:

| Variable | Default | Meaning |
|---|---|---|
| `ANEKDOT_MCP_TOKEN` | empty | Bearer token HTTP clients must send (`Authorization: Bearer …`); empty means no check |
| `ANEKDOT_URL` | `https://www.anekdot.ru` | site root |
| `IPV4_ONLY` | `false` | dial the site over IPv4 only (for networks where IPv6 resolves but does not route) |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` (JSON on stderr); also the `-log-level` flag |

The live test against the real site (its markup changes without notice):
`ANEKDOT_LIVE=1 go test ./internal/anekdot -run AnekdotLive -v`.

## License

MIT, see [LICENSE](LICENSE).
