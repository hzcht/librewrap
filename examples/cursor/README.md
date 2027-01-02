# Cursor with librewrap

Cursor's built-in models speak to OpenAI-compatible endpoints when the OpenAI
base URL override is enabled:

1. Start librewrap (`librewrap --config config.yaml`).
2. Open Cursor Settings -> Models.
3. Enable the OpenAI API key override and set:
   - **Base URL**: `http://127.0.0.1:8080/v1` (adjust `server.listen` if needed)
   - **API key**: `librewrap-local` (dummy; or your `server.api_key`)
   - **Model**: `librewrap/auto` (or `librewrap/free`, `librewrap/cheap`,
     `librewrap/local`)
4. Verify with a short chat; `librewrap doctor` warns if the default model in
   `opencode.jsonc`/other client config bypasses librewrap.

Cursor model lists are cached by the client; restart Cursor after changing
librewrap aliases. Cursor's proprietary features (composer-specific prompts)
still go through the OpenAI endpoint only where Cursor allows a custom model.
If your Cursor version does not allow custom model IDs, use the Continue
extension with [`../continue/config.yaml`](../continue/config.yaml).

Sticky sessions: Cursor may not send an explicit session header; librewrap falls
back to `prompt_cache_key`/`user`/fingerprint/client hash per alias config. Do
not configure a static shared `X-Session-ID` for all users.
