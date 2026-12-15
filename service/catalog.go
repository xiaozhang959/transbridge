package service

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"transbridge/cache"
	"transbridge/translator"
)

type catalog struct {
	Routes   []translator.Route
	Entries  []string
	Revision string
	raw      string
}
type endpoint struct{ URL, Key string }

var errStore = errors.New("无法读取渠道配置，请检查 Redis 或加密密钥")

func (s *TranslationService) SetMasterKey(secret string) {
	if len(secret) >= 32 {
		sum := sha256.Sum256([]byte("transbridge:channels:v1:" + secret))
		block, _ := aes.NewCipher(sum[:])
		s.pool.box, _ = cipher.NewGCM(block)
	}
}
func (s *TranslationService) load(ctx context.Context) (catalog, error) {
	c := catalog{Routes: s.modelManager.Initial()}
	if db := s.pool.store; db != nil {
		v, e := db.Get(ctx, s.key())
		if e != nil && !errors.Is(e, cache.ErrCacheMiss) {
			return c, errStore
		}
		if e == nil {
			if strings.HasPrefix(v, "[") {
				e = json.Unmarshal([]byte(v), &c.Routes)
			} else {
				e = json.Unmarshal([]byte(v), &c)
			}
			if e != nil || len(c.Routes) == 0 || len(c.Entries) > 32 {
				return c, errStore
			}
			c.raw = v
		}
	}
	return c, nil
}
func (s *TranslationService) version(c catalog) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.key()+":"+c.raw)))
}
func (s *TranslationService) persist(ctx context.Context, c catalog) error {
	if s.pool.store == nil {
		return errors.New("需要 Redis 持久存储")
	}
	c.Revision = requestID()
	next, _ := json.Marshal(c)
	ok, e := s.pool.store.CompareAndSet(ctx, s.key(), "", c.raw, string(next))
	if e != nil {
		return errStore
	}
	if !ok {
		return ErrConflict
	}
	return nil
}
func (s *TranslationService) open(c catalog, i int) (endpoint, error) {
	var p endpoint
	box := s.pool.box
	if box == nil || i < 0 || i >= len(c.Entries) {
		return p, errStore
	}
	v, e := base64.RawStdEncoding.DecodeString(c.Entries[i])
	if e != nil || len(v) < box.NonceSize() {
		return p, errStore
	}
	plain, e := box.Open(nil, v[:box.NonceSize()], v[box.NonceSize():], []byte(fmt.Sprintf("%s:%d", s.key(), i)))
	if e != nil || json.Unmarshal(plain, &p) != nil {
		return p, errStore
	}
	return p, nil
}
func (s *TranslationService) build(c catalog, r translator.Route) (translator.Translator, error) {
	idx := r.Channel - len(s.modelManager.Channels())
	if idx < 0 {
		return s.modelManager.Build(r)
	}
	p, e := s.open(c, idx)
	if e != nil {
		return nil, e
	}
	if !validModel(r.Model) {
		return nil, errors.New("无效模型")
	}
	t := translator.NewOpenAITranslator("openai", p.URL, p.Key, r.Model, 20, 0, 0, 0)
	t.Client = publicClient
	return t, nil
}
func validModel(v string) bool {
	return len(v) > 0 && len(v) <= 160 && !strings.ContainsAny(v, " \r\n\t\x00")
}

// Only allow public HTTPS destinations. Resolve once per connection and dial the
// validated numeric address, while the transport verifies TLS for the hostname.
func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, block := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "2002::/16", "2001::/32"} {
		if netip.MustParsePrefix(block).Contains(ip) {
			return false
		}
	}
	return ip.Is4() || netip.MustParsePrefix("2000::/3").Contains(ip)
}

var publicClient = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{TLSHandshakeTimeout: 6 * time.Second, IdleConnTimeout: 30 * time.Second, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, e := net.SplitHostPort(address)
	if e != nil || port != "443" {
		return nil, errors.New("invalid endpoint")
	}
	ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if e != nil {
		return nil, e
	}
	d := net.Dialer{Timeout: 4 * time.Second}
	for _, ip := range ips {
		if publicIP(ip) {
			conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
		}
	}
	return nil, errors.New("no public endpoint")
}}}

func normalizeURL(raw string) (string, error) {
	u, e := url.Parse(strings.TrimSpace(raw))
	bad := errors.New("请填写公网 HTTPS 地址，不能含账号、查询参数、片段或非 443 端口")
	if e != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Port() != "" && u.Port() != "443" || len(raw) > 512 || strings.Contains(u.Host, "%") {
		return "", bad
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, e := netip.ParseAddr(host); e == nil {
		if !publicIP(ip) {
			return "", bad
		}
	} else if !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return "", bad
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path == "" {
		u.Path = "/v1"
	}
	if !strings.HasSuffix(u.Path, "/chat/completions") {
		u.Path += "/chat/completions"
	}
	return u.String(), nil
}
func (s *TranslationService) AddChannel(ctx context.Context, raw, key, names, ticket, owner, session string) error {
	box := s.pool.box
	db := s.pool.store
	if box == nil || db == nil {
		return errStore
	}
	address, e := normalizeURL(raw)
	if e != nil {
		return e
	}
	key = strings.TrimSpace(key)
	if len(key) < 4 || len(key) > 4096 || strings.ContainsAny(key, " \r\n\x00\t") {
		return errors.New("请检查接口密钥格式")
	}
	c, e := s.load(ctx)
	if e != nil {
		return e
	}
	if len(c.Entries) >= 32 {
		return errors.New("动态接口达到上限")
	}
	i := len(c.Entries)
	channel := len(s.modelManager.Channels()) + i
	seen := map[string]bool{}
	for _, model := range strings.FieldsFunc(names, func(r rune) bool { return strings.ContainsRune(",，\n", r) }) {
		model = strings.TrimSpace(model)
		if !validModel(model) || seen[model] {
			return errors.New("模型 ID 重复或格式错误")
		}
		seen[model] = true
		c.Routes = append(c.Routes, translator.Route{Channel: channel, Model: model, Disabled: true})
	}
	if len(seen) == 0 || len(c.Routes) > 48 {
		return errors.New("请填写模型，路由合计不超过 48 条")
	}
	nonce := make([]byte, box.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return errStore
	}
	p, _ := json.Marshal(endpoint{address, key})
	ciphertext := box.Seal(nonce, nonce, p, []byte(fmt.Sprintf("%s:%d", s.key(), i)))
	c.Entries = append(c.Entries, base64.RawStdEncoding.EncodeToString(ciphertext))
	if !db.UseForm(ctx, ticket, owner, session) {
		return errors.New("表单已提交或已过期，请重新打开管理面板")
	}
	return s.persist(ctx, c)
}
