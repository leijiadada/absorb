package store

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// NewModelID 生成模型配置 ID（16 字节随机 hex）。
func NewModelID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("mc-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// triFromBool 将布尔思考开关转为三态（true=1 开，false=2 关；0=跟随默认）。
func triFromBool(b bool) int {
	if b {
		return 1
	}
	return 2
}
