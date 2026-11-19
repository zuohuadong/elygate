# Changelog

## 1

- Initial Codex identity fingerprint plugin: normalizes `User-Agent`, `originator`,
  `version` and the WebSocket beta flag on ChatGPT Codex upstream traffic, on both the
  Responses WebSocket handshake and the HTTP passthrough route.

## 2

- Add a `headers` map so any other identity header (`session_id`, `conversation_id`,
  `ChatGPT-Account-ID`, `x-codex-*`, ...) can be added or overridden on both the
  handshake and the HTTP passthrough route. Names the relay owns — the upgrade
  handshake, `Host`, `Content-Length`, `Cookie`, `Authorization`, `Origin` and the
  `Sec-WebSocket-*` set — are refused at load time instead of being dropped silently.
