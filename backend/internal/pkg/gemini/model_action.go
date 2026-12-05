package gemini

import "strings"

// Gemini 原生接口 URL `{model}:{action}` 里的动作名。
const (
	ActionGenerateContent       = "generateContent"
	ActionStreamGenerateContent = "streamGenerateContent"
	ActionCountTokens           = "countTokens"
)

// ParseModelAction 解析 Gemini 原生 URL 的 `{model}:{action}`（兼容 `{model}/{action}`
// 以及客户端从模型列表直接拼接的重复 `models/{model}:{action}` 前缀），
// 入参是去掉开头 "/" 的路由参数。网关 handler 与分组准入中间件共用这一份解析，
// 保证两边对同一请求看到的是同一个动作。
func ParseModelAction(rest string) (model, action string, ok bool) {
	rest = strings.TrimSpace(rest)
	// Standard: {model}:{action}
	if i := strings.Index(rest, ":"); i > 0 && i < len(rest)-1 {
		model = strings.TrimSpace(strings.TrimPrefix(rest[:i], "models/"))
		action = strings.TrimSpace(rest[i+1:])
		if model == "" || action == "" {
			return "", "", false
		}
		return model, action, true
	}
	// Fallback: {model}/{action} (also tolerates single leading "models/")
	if trimmed := strings.TrimPrefix(rest, "models/"); trimmed != rest && strings.Contains(trimmed, "/") {
		rest = trimmed
	}
	if i := strings.Index(rest, "/"); i > 0 && i < len(rest)-1 {
		model = strings.TrimSpace(rest[:i])
		action = strings.TrimSpace(rest[i+1:])
		if model == "" || action == "" {
			return "", "", false
		}
		return model, action, true
	}
	return "", "", false
}
