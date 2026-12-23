package unicornutil

import "github.com/web-infra-dev/rslint/internal/utils"

// QuoteString delegates to [utils.QuoteString].
func QuoteString(value string, quote byte) string {
	return utils.QuoteString(value, quote)
}
