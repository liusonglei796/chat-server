package auth

import (
	"fmt"

	"github.com/go-kratos/kratos/v2/middleware/logging"
)

var (
	_ logging.Redacter = (*LoginRequest)(nil)
	_ logging.Redacter = (*RegisterRequest)(nil)
	_ logging.Redacter = (*ValidateTokenIDRequest)(nil)
)

func (x *LoginRequest) Redact() string {
	if x == nil {
		return ""
	}
	return fmt.Sprintf("username:%q password:\"[REDACTED]\" client_ip:%q", x.GetUsername(), x.GetClientIp())
}

func (x *RegisterRequest) Redact() string {
	if x == nil {
		return ""
	}
	return fmt.Sprintf("username:%q password:\"[REDACTED]\" client_ip:%q client_token:%q", x.GetUsername(), x.GetClientIp(), x.GetClientToken())
}

func (x *ValidateTokenIDRequest) Redact() string {
	if x == nil {
		return ""
	}
	return fmt.Sprintf("user_id:%q token_id:\"[REDACTED]\"", x.GetUserId())
}
