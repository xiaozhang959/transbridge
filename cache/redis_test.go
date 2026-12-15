package cache

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"
)

func TestRedisPreference(t *testing.T) {
	port, _ := strconv.Atoi(os.Getenv("TEST_REDIS_PORT"))
	if port == 0 {
		t.Skip("set TEST_REDIS_PORT to an isolated local Redis")
	}
	ctx := context.Background()
	key := fmt.Sprintf("telegram:auto_translate:test:%d", time.Now().UnixNano())
	opts := RedisCacheOptions{Host: "127.0.0.1", Port: port}
	a, b := NewRedisCache(opts), NewRedisCache(opts)
	defer a.Close(ctx)
	defer b.Close(ctx)
	check := func(c *RedisCache, id int64, action string, want bool) {
		t.Helper()
		got, e := c.Auto(ctx, key, id, action)
		if e != nil || got != want {
			t.Fatalf("%s: %v %v", action, got, e)
		}
	}
	check(a, 1, "", true)
	check(b, 1, "", true)
	check(b, 2, "off", false)
	check(a, 1, "on", false)
	check(a, 3, "on", true)
	check(b, 4, "status", true)
	if ttl, err := a.client.TTL(ctx, key).Result(); err != nil || ttl != -1 {
		t.Fatalf("ttl %v %v", ttl, err)
	}
}
