package mgmt

import (
	"regexp"
	"strings"
)

var (
	reBearer      = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9\-._~+/]+=*`)
	reAWS4        = regexp.MustCompile(`(?i)(Credential|Signature)=[^,\s&]+`)
	reQuerySecret = regexp.MustCompile(`(?i)(access_token|refresh_token|client_secret|id_token|code|signature|X-Amz-Signature|X-Amz-Credential|X-Amz-Security-Token|upload_id|upload_url)=[^&\s]+`)
	reWebhook     = regexp.MustCompile(`https://(?:discord(?:app)?\.com)/api/webhooks/[^\s"]+`)
)

// RedactString strips secrets, bearer tokens, SigV4 signatures, signed query params, and webhook URLs.
func RedactString(s string) string {
	s = reBearer.ReplaceAllString(s, "${1}[REDACTED]")
	s = reAWS4.ReplaceAllString(s, "${1}=[REDACTED]")
	s = reQuerySecret.ReplaceAllString(s, "${1}=[REDACTED]")
	s = reWebhook.ReplaceAllString(s, "https://discord.com/api/webhooks/[REDACTED]")
	return s
}

// RedactMap recursively copies m with sensitive keys and values redacted.
func RedactMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		lk := strings.ToLower(k)
		if strings.Contains(lk, "secret") || strings.Contains(lk, "password") ||
			strings.Contains(lk, "token") || strings.Contains(lk, "authorization") ||
			strings.Contains(lk, "sessionuri") || strings.Contains(lk, "session_uri") ||
			strings.Contains(lk, "upload_url") || strings.Contains(lk, "webhook") ||
			strings.Contains(lk, "credential") || strings.Contains(lk, "cookie") ||
			strings.Contains(lk, "csrf") || strings.Contains(lk, "privatekey") ||
			strings.Contains(lk, "private_key") {
			out[k] = "[REDACTED]"
			continue
		}
		switch tv := v.(type) {
		case string:
			out[k] = RedactString(tv)
		case map[string]any:
			out[k] = RedactMap(tv)
		default:
			out[k] = v
		}
	}
	return out
}
