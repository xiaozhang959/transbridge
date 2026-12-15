package cache

import (
	"context"
	"crypto/tls"
	"fmt"
	"time"

	"github.com/go-redis/redis/v8"
)

type RedisCache struct {
	client     *redis.Client
	defaultTTL time.Duration
	permanent  bool
}

// NewRedisCache 创建一个新的Redis缓存
func NewRedisCache(opts RedisCacheOptions) *RedisCache {
	redisOptions := &redis.Options{
		Addr:     fmt.Sprintf("%s:%d", opts.Host, opts.Port),
		Password: opts.Password,
		DB:       opts.DB,
	}
	if opts.TLS {
		redisOptions.TLSConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
		}
	}

	client := redis.NewClient(redisOptions)

	// 设置默认TTL
	defaultTTL := opts.DefaultTTL
	if defaultTTL <= 0 && !opts.Permanent {
		defaultTTL = 24 * time.Hour // 默认1天
	}

	return &RedisCache{
		client:     client,
		defaultTTL: defaultTTL,
		permanent:  opts.Permanent,
	}
}

// Get 从缓存中获取值
func (c *RedisCache) Get(ctx context.Context, key string) (string, error) {
	val, err := c.client.Get(ctx, key).Result()
	if err == redis.Nil {
		return "", ErrCacheMiss
	}
	return val, err
}

// Set 将值存入缓存
func (c *RedisCache) Set(ctx context.Context, key string, value string, ttl time.Duration) error {
	var expiration time.Duration

	// 处理过期时间
	if ttl < 0 || c.permanent {
		// 永久存储，使用Redis的0表示永不过期
		expiration = 0
	} else if ttl == 0 {
		// 使用默认过期时间
		if c.defaultTTL > 0 {
			expiration = c.defaultTTL
		} else {
			expiration = 0 // 默认过期时间为0也表示永久
		}
	} else {
		// 使用指定的过期时间
		expiration = ttl
	}

	return c.client.Set(ctx, key, value, expiration).Err()
}

// Auto atomically updates a permanent preference and rejects duplicate / older
// Telegram commands in the same chat. Keep the original boolean key for upgrades.
func (c *RedisCache) Auto(ctx context.Context, key string, messageID int64, action string) (bool, error) {
	if action == "status" {
		value, err := c.Get(ctx, key)
		if err == ErrCacheMiss {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if value != "true" && value != "false" {
			return false, fmt.Errorf("invalid preference")
		}
		return value == "true", nil
	}
	const script = `
 local old = redis.call('GET',KEYS[1]) or 'false'
 if old ~= 'true' and old ~= 'false' then return redis.error_reply('invalid preference') end
 local last = redis.call('GET',KEYS[2])
 if last and tonumber(ARGV[1]) <= tonumber(last) then return old end
 local value = 'false'
 if ARGV[2]=='on' or (ARGV[2]=='' and old=='false') then value='true' end
 redis.call('MSET',KEYS[1],value,KEYS[2],ARGV[1]);redis.call('SET',KEYS[3],'used','EX',1)
 return value`
	v, err := c.client.Eval(ctx, script, []string{key, key + ":last", key + ":panel"}, messageID, action).Text()
	return v == "true", err
}

// PanelPreference binds one action to the latest private panel. Redis serializes
// it with /auto commands, which invalidate old panels without changing the user key.
func (c *RedisCache) PanelPreference(ctx context.Context, key, nonce, action string) (bool, error) {
	const script = `local old=redis.call('GET',KEYS[1]) or 'false'
 if old~='true' and old~='false' then return redis.error_reply('invalid preference') end
 if ARGV[2]=='view' then
  local next='on'; if old=='true' then next='off' end
  redis.call('SET',KEYS[2],ARGV[1]..':'..next,'EX',600);return old
 end
 if redis.call('GET',KEYS[2])~=ARGV[1]..':'..ARGV[2] then return 'stale' end
 local value='false';if ARGV[2]=='on' then value='true' end
 redis.call('SET',KEYS[1],value);redis.call('SET',KEYS[2],'used','EX',1);return value`
	if len(nonce) != 32 || (action != "view" && action != "on" && action != "off") {
		return false, fmt.Errorf("invalid action")
	}
	value, e := c.client.Eval(ctx, script, []string{key, key + ":panel"}, nonce, action).Text()
	if e != nil || value == "stale" {
		return false, fmt.Errorf("preference expired or unavailable")
	}
	return value == "true", nil
}

// UseForm marks a short-lived owner ticket and Telegram launch as spent, atomically.
func (c *RedisCache) UseForm(ctx context.Context, ticket, owner, session string) bool {
	const script = `if redis.call('GET',KEYS[1])~=ARGV[1] or redis.call('EXISTS',KEYS[2])==1 then return 0 end
 redis.call('SET',KEYS[1],'used','EX',360)
 redis.call('SET',KEYS[2],'used','EX',360)
 return 1`
	n, e := c.client.Eval(ctx, script, []string{"tb:form:" + ticket, "tb:launch:" + session}, owner).Int()
	return e == nil && n == 1
}

// CompareAndSet prevents simultaneous editors from losing changes.
func (c *RedisCache) CompareAndSet(ctx context.Context, key, initial, prior, next string) (bool, error) {
	const script = `local old=redis.call('GET',KEYS[1]) or ARGV[1]
 if old~=ARGV[2] then return 0 end
 redis.call('SET',KEYS[1],ARGV[3]);return 1`
	n, err := c.client.Eval(ctx, script, []string{key}, initial, prior, next).Int()
	return n == 1, err
}

// Clear 清空缓存
func (c *RedisCache) Clear(ctx context.Context) error {
	// This database can also contain permanent preferences and routing rules.
	return fmt.Errorf("database-wide clear disabled: shared state store")
}

// Close 关闭Redis连接
func (c *RedisCache) Close(ctx context.Context) error {
	return c.client.Close()
}
