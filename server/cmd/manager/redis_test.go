package main

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

func TestBillingRedisOptional(t *testing.T) {
	for _, value := range []string{"", "   ", "https://example.invalid"} {
		if client := billingRedis(value); client != nil {
			client.Close()
			t.Fatal("expected Redis to be disabled")
		}
	}
	// 未启动 Redis 时也应创建客户端，恢复后下一次查询即可使用。
	client := billingRedis("redis://127.0.0.1:1")
	if client == nil {
		t.Fatal("Redis availability should not be required on startup")
	}
	defer client.Close()
	opts := client.Options()
	if opts.MaxRetries != 0 || opts.DialerRetries != 1 || !opts.ContextTimeoutEnabled {
		t.Fatal("unexpected Redis retry or timeout settings")
	}
}

func TestBillingRedisConnect(t *testing.T) {
	instance := miniredis.RunT(t)
	instance.RequireAuth("test")
	client := billingRedis("redis://:test@" + instance.Addr() + "/2")
	if client == nil {
		t.Fatal("expected Redis client")
	}
	defer client.Close()
	if err := client.Set(t.Context(), "test-key", "value", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if value, err := instance.DB(2).Get("test-key"); err != nil || value != "value" {
		t.Fatalf("unexpected cache entry %q, %v", value, err)
	}
}
