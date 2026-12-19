package service

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const openAIDrainKey = "openai_stream_drain"
const openAIDrainGrace = 5 * time.Second

type openAIStreamDrain struct {
	start        func()
	disconnected atomic.Bool
}

// 在收到响应头前也监听客户端取消；正常连接不设总生成时限。
func bindOpenAIStreamDrain(ctx context.Context, c *gin.Context, account *Account, req *http.Request, stream bool) (*http.Request, func()) {
	if !stream || account.Platform != PlatformOpenAI {
		return req, func() {}
	}
	upstream, cancel := context.WithCancel(context.WithoutCancel(req.Context()))
	d := &openAIStreamDrain{}
	log := logger.FromContext(ctx).With(zap.Int64("account_id", account.ID))
	d.start = sync.OnceFunc(func() {
		d.disconnected.Store(true)
		timer := time.AfterFunc(openAIDrainGrace, func() {
			cancel()
			log.Info("openai.stream_drain_timeout")
		})
		context.AfterFunc(upstream, func() { timer.Stop() })
		log.Info("openai.stream_drain_started")
	})
	c.Set(openAIDrainKey, d)
	stop := context.AfterFunc(ctx, d.start)
	return req.WithContext(upstream), func() {
		stop()
		cancel()
	}
}

func openAIDrainForRequest(c *gin.Context) *openAIStreamDrain {
	if c == nil {
		return nil
	}
	v, _ := c.Get(openAIDrainKey)
	d, _ := v.(*openAIStreamDrain)
	return d
}

// 写失败可能先于请求上下文取消；两种信号共用一个截止时间。
func markOpenAIClientDisconnected(c *gin.Context, disconnected *bool) {
	*disconnected = true
	if d := openAIDrainForRequest(c); d != nil {
		d.start()
	}
}

// OpenAIClientDisconnected 也识别请求上下文尚未取消时的下游写入失败。
func OpenAIClientDisconnected(c *gin.Context) bool {
	d := openAIDrainForRequest(c)
	return d != nil && d.disconnected.Load()
}

// 断连后只保留上游明确给出的用量，不估算未收到的 token。
func openAIDrainResultError(usage *OpenAIUsage) error {
	if usage != nil && *usage != (OpenAIUsage{}) {
		return nil
	}
	return context.Canceled
}

func finishOpenAIBridgeDrain(c *gin.Context, result *OpenAIForwardResult, err error) error {
	if result == nil || !OpenAIClientDisconnected(c) {
		return err
	}
	result.ClientDisconnect = true
	if err != nil {
		return openAIDrainResultError(&result.Usage)
	}
	return nil
}
