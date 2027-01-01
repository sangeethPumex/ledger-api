package nim

import (
	"errors"
	"os"
)

const (
	krutrimURL = "https://cloud.olakrutrim.com/v1/chat/completions"
	geminiURL  = "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions"
)

// FromEnv returns the clients for message parsing and for chat. With KRUTRIM_API_KEY set both run on Krutrim,
// otherwise on Gemini. They are separate clients so a parsing backlog never makes chat wait for a pacing slot.
func FromEnv() (parse, chat *Client, err error) {
	if key := os.Getenv("KRUTRIM_API_KEY"); key != "" {
		parse = New(krutrimURL, key, envOr("KRUTRIM_MODEL", "gpt-oss-20b"))
		parse.MinGap = GapFromEnv("KRUTRIM_MIN_GAP_SECONDS")
		return parse, New(krutrimURL, key, envOr("KRUTRIM_CHAT_MODEL", "gpt-oss-120b")), nil
	}
	key, model := os.Getenv("GEMINI_API_KEY"), os.Getenv("GEMINI_MODEL")
	if key == "" || model == "" {
		return nil, nil, errors.New("set KRUTRIM_API_KEY, or GEMINI_API_KEY and GEMINI_MODEL")
	}
	parse = New(geminiURL, key, model)
	parse.MinGap = GapFromEnv("GEMINI_MIN_GAP_SECONDS")
	return parse, New(geminiURL, key, model), nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
