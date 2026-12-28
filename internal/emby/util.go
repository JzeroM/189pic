package emby

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
)

// NormalizeBaseURL validates a complete http(s) app base URL used in STRM.
func NormalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("请填写模块访问地址")
	}
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return "", errors.New("模块访问地址必须以 http:// 或 https:// 开头，例如 http://192.168.1.10:9999")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("模块访问地址格式无效")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("模块访问地址仅支持 http:// 或 https://")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("模块访问地址不能包含查询参数或 #")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// NormalizeBackendURL validates the Emby server backend URL.
func NormalizeBackendURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return "", errors.New("Emby 后端地址必须以 http:// 或 https:// 开头")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("Emby 后端地址格式无效")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func safeRelPath(parts ...string) string {
	cleaned := path.Clean("/" + path.Join(parts...))
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func safeJoinUnder(base, rel string) (string, error) {
	rel = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	cleanBase := filepath.Clean(base)
	full := filepath.Clean(filepath.Join(cleanBase, filepath.FromSlash(rel)))
	if full != cleanBase && !strings.HasPrefix(full, cleanBase+string(filepath.Separator)) {
		return "", errors.New("非法路径")
	}
	return full, nil
}

func safeMediaName(name string) (base, ext string) {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(strings.ReplaceAll(name, "/", "_"), "\\", "_")
	name = strings.ReplaceAll(name, "\x00", "_")
	ext = path.Ext(name)
	base = strings.TrimSuffix(name, ext)
	base = strings.Trim(base, " .")
	if base == "" || base == "." || base == ".." {
		base = "video"
	}
	return base, ext
}

// STRMName converts restored media name to .strm name.
func STRMName(targetName string) string {
	base, _ := safeMediaName(targetName)
	return base + ".strm"
}

func tempRestoreName(targetName, token string, now time.Time) string {
	base, ext := safeMediaName(targetName)
	if len(base) > 120 {
		base = base[:120]
	}
	short := token
	if len(short) > 8 {
		short = short[:8]
	}
	return fmt.Sprintf("%s.%s-%d%s", base, short, now.UnixNano(), ext)
}

func newToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func atomicWriteFile(file string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".strm-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(name)
		if werr != nil {
			return werr
		}
		return cerr
	}
	return os.Rename(name, file)
}

// NormalizeCASInfo validates a decoded CAS payload and resolves its effective
// slice size. New 189pic CAS files carry slice_size; legacy five-field CAS
// files fall back to cas.SliceSize(size).
func NormalizeCASInfo(info *cas.Info) (effectiveSlice int64, source string, err error) {
	if info == nil {
		return 0, "", errors.New("CAS 为空")
	}
	if info.Size < 0 {
		return 0, "", errors.New("CAS 文件大小无效")
	}
	if strings.TrimSpace(info.MD5) == "" {
		return 0, "", errors.New("CAS 缺少文件 MD5")
	}
	if info.SliceSize < 0 {
		return 0, "", errors.New("CAS 分片大小无效")
	}
	if info.SliceSize > 0 {
		effectiveSlice = info.SliceSize
		source = "payload"
	} else {
		effectiveSlice = cas.SliceSize(info.Size)
		source = "formula"
	}
	if effectiveSlice <= 0 {
		return 0, "", errors.New("CAS 分片大小无效")
	}
	if info.Size > 0 {
		parts := cas.ExpectedParts(info.Size, effectiveSlice)
		if parts > cas.MaxPartsLarge {
			return 0, "", fmt.Errorf("CAS 分片数量超过上限: %d", parts)
		}
		if len(info.SliceMD5s) > 0 && len(info.SliceMD5s) != parts {
			return 0, "", fmt.Errorf("CAS 分片摘要数量不匹配: %d != %d", len(info.SliceMD5s), parts)
		}
	}
	info.MD5 = strings.ToUpper(strings.TrimSpace(info.MD5))
	info.SliceMD5 = strings.ToUpper(strings.TrimSpace(info.SliceMD5))
	if len(info.SliceMD5s) > 0 {
		for i := range info.SliceMD5s {
			info.SliceMD5s[i] = strings.ToUpper(strings.TrimSpace(info.SliceMD5s[i]))
		}
	}
	if info.SliceMD5 == "" {
		if info.Size <= effectiveSlice {
			info.SliceMD5 = info.MD5
		} else if len(info.SliceMD5s) > 0 {
			joined := strings.Join(info.SliceMD5s, "\n")
			sum := md5.Sum([]byte(joined))
			info.SliceMD5 = strings.ToUpper(hex.EncodeToString(sum[:]))
		} else {
			return 0, "", errors.New("多分片旧 CAS 缺少 sliceMd5 且没有分片摘要列表")
		}
	}
	if len(info.SliceMD5s) == 1 && info.Size <= effectiveSlice && info.SliceMD5s[0] != info.MD5 {
		return 0, "", errors.New("CAS 单分片摘要与文件 MD5 不一致")
	}
	return effectiveSlice, source, nil
}

var builtinTianyiDirectHosts = []string{
	"ctyun.cn", "ctyunxs.cn", "cloudcube.telecomjs.com", "cloudcube.wuxi.cn", "shusheng1.mini189.cn",
}

func hostMatches(host string, domains []string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	for _, d := range domains {
		d = strings.ToLower(strings.Trim(strings.TrimSpace(d), "."))
		d = strings.TrimPrefix(d, "*.")
		if d == "" {
			continue
		}
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// ValidateDirectURL upgrades http to https and checks the host against the
// built-in Tianyi CDN list plus optional extras. Unknown hosts are allowed
// unless strict is set.
func ValidateDirectURL(raw, extra string, strict bool) (string, bool, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return "", false, errors.New("直链地址无效")
	}
	if strings.HasPrefix(raw, "http://") {
		raw = "https://" + strings.TrimPrefix(raw, "http://")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false, errors.New("直链地址无效")
	}
	domains := append([]string{}, builtinTianyiDirectHosts...)
	for _, x := range strings.FieldsFunc(extra, func(r rune) bool { return r == ',' || r == '\n' || r == ';' || r == ' ' }) {
		if strings.TrimSpace(x) != "" {
			domains = append(domains, strings.TrimSpace(x))
		}
	}
	known := hostMatches(u.Host, domains)
	if strict && !known {
		return raw, false, fmt.Errorf("直链域名不在天翼白名单: %s", u.Hostname())
	}
	return raw, known, nil
}

// KnownTianyiDirectHost reports whether raw URL host is a built-in/extra host.
func KnownTianyiDirectHost(raw, extra string) bool {
	_, known, err := ValidateDirectURL(raw, extra, false)
	return err == nil && known
}
