package core

import (
	"errors"
	"io/ioutil"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"

	log "github.com/cihub/seelog"
	"gopkg.in/yaml.v2"
)

var (
	HOME      = "data"
	TEMP_DIR  = filepath.Join(HOME, "temp")
	HIS_FILE  = filepath.Join(HOME, "history.yaml")
	SQUASHFS  = true
	CONF      *YamlCfg
	CONF_PATH = "cfg.yaml"
	INTERVAL  = 60
)

// SaveConfig writes CONF back to the file it was loaded from.
func SaveConfig() error {
	CONF.NormalizeRepos()
	b, err := yaml.Marshal(CONF)
	if err != nil {
		return err
	}
	return ioutil.WriteFile(CONF_PATH, b, 0644)
}

func RepoID(r Repo) string {
	if r.Name != "" {
		return r.Name
	}
	return r.Registry
}

func FindRepoIndex(repos []Repo, id string) int {
	if id == "" {
		return 0
	}
	for i, r := range repos {
		if RepoID(r) == id {
			return i
		}
	}
	return 0
}

// FindRepo returns the repository with the given ID(name or registry).
func FindRepo(repos []Repo, id string) *Repo {
	for i := range repos {
		if RepoID(repos[i]) == id {
			return &repos[i]
		}
	}
	return nil
}

type Repo struct {
	Name       string            `yaml:"name,omitempty"`
	User       string            `yaml:"user"`
	Registry   string            `yaml:"registry"`
	Password   string            `yaml:"password"`
	Repository string            `yaml:"repository,omitempty"`
	Proxy      string            `yaml:"proxy,omitempty"`
	Hosts      map[string]string `yaml:"hosts,omitempty"`
}

type YamlCfg struct {
	// Repos 是统一的仓库列表，源仓库和目标仓库都从这里选择。
	Repos []Repo `yaml:"repos,omitempty"`
	// SrcRepos/DstRepos 仅用于兼容旧版 source/target 两段配置，加载后会合并进 Repos。
	SrcRepos      []Repo           `yaml:"source,omitempty"`
	DstRepos      []Repo           `yaml:"target,omitempty"`
	SrcSelected   string           `yaml:"src_selected,omitempty"`
	DstSelected   string           `yaml:"dst_selected,omitempty"`
	MaxConn       int              `yaml:"maxconn,omitempty"`
	Retries       int              `yaml:"retries,omitempty"`
	SingleFile    bool             `yaml:"singlefile,omitempty"`
	DockerFile    bool             `yaml:"dockerfile,omitempty"`
	Increment     bool             `yaml:"increment,omitempty"`
	Compressor    string           `yaml:"compressor,omitempty"`
	Squashfs      string           `yaml:"squashfs,omitempty"`
	Cache         LocalCache       `yaml:"cache,omitempty"`
	Lang          string           `yaml:"lang,omitempty"`
	KeepTemp      bool             `yaml:"keeptemp,omitempty"`
	OutPrefix     string           `yaml:"outprefix,omitempty"`
	Interval      int              `yaml:"interval,omitempty"`
	DingTalk      []DingTalkAccess `yaml:"dingtalk,omitempty"`
	SkipTlsVerify bool             `yaml:"skiptlsverify,omitempty"`
}

// NormalizeRepos 把旧版 source/target 两段配置全部归集到统一的 repos 列表。
// 已经存在 repos 时也会补齐旧配置中缺失的仓库，避免升级后仓库或默认选中项丢失。
func (c *YamlCfg) NormalizeRepos() {
	if c.SrcSelected == "" && len(c.SrcRepos) > 0 {
		c.SrcSelected = RepoID(c.SrcRepos[0])
	}
	if c.DstSelected == "" && len(c.DstRepos) > 0 {
		c.DstSelected = RepoID(c.DstRepos[0])
	}
	for _, r := range c.SrcRepos {
		c.addRepoIfMissing(r)
	}
	for _, r := range c.DstRepos {
		c.addRepoIfMissing(r)
	}
	c.SrcRepos = nil
	c.DstRepos = nil
}

func (c *YamlCfg) addRepoIfMissing(r Repo) {
	for _, exist := range c.Repos {
		if reflect.DeepEqual(exist, r) {
			return
		}
	}
	c.Repos = append(c.Repos, r)
}

func CheckInvalidChar(text string) bool {
	f := func(r rune) bool {
		return r < ' ' || r > '~'
	}
	return strings.IndexFunc(text, f) != -1
}

// OutPrefixSplit splits CONF.OutPrefix into a subdirectory part and a filename prefix part.
func OutPrefixSplit() (dir string, prefix string) {
	p := CONF.OutPrefix
	if p == "" {
		return "", ""
	}
	if idx := strings.LastIndexAny(p, `/\`); idx > 0 {
		return p[:idx], p[idx+1:]
	}
	return "", p
}

// WriteMetaFile stats the data files recorded in the context metadata and
// writes the paired meta yaml file next to them, used by singlefile mode.
func WriteMetaFile(ctx *TaskContext, pathname string, filename string) error {
	for k := range ctx.CompMeta.Datafiles {
		i, err := os.Stat(filepath.Join(pathname, k))
		if err != nil {
			return ctx.Errorf(I18n.Sprintf("Stat data file failed: %v", err))
		}
		ctx.CompMeta.AddDatafile(k, i.Size())
	}
	b, err := yaml.Marshal(ctx.CompMeta)
	if err != nil {
		return ctx.Errorf(I18n.Sprintf("Save meta yaml file failed: %v", err))
	}
	metaFile := filepath.Join(pathname, filename+"_meta.yaml")
	if err := ioutil.WriteFile(metaFile, b, os.ModePerm); err != nil {
		return ctx.Errorf(I18n.Sprintf("Save meta yaml file failed: %v", err))
	}
	ctx.Info(I18n.Sprintf("Create meta file: %s", metaFile))
	return nil
}

// sanitizeFilename replaces characters that are invalid in file names.
func sanitizeFilename(name string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
}

var imageFileLocks sync.Map

// lockImageFile serializes writers of the same output file so that a duplicate
// image name safely overwrites the previous file, and returns the unlock func.
func lockImageFile(key string) func() {
	v, _ := imageFileLocks.LoadOrStore(key, new(sync.Mutex))
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// "Http" endpoint or Skip TLS Verify
func InsecureTarget(endpoint string) bool {
	return !strings.HasPrefix(endpoint, "https") || CONF.SkipTlsVerify
}

// NormalizeHosts 校验仓库的 hosts 映射，键和值都是 主机 或 主机:端口，
// 映射里省略端口时沿用请求原本的端口。
func NormalizeHosts(raw map[string]string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	hosts := make(map[string]string, len(raw))
	for from, to := range raw {
		key, err := normalizeHostAddr(from)
		if err != nil {
			return nil, errors.New(I18n.Sprintf("Invalid hosts entry %s: %v", from, err))
		}
		value, err := normalizeHostAddr(to)
		if err != nil {
			return nil, errors.New(I18n.Sprintf("Invalid hosts entry %s: %v", from, err))
		}
		hosts[key] = value
	}
	return hosts, nil
}

func normalizeHostAddr(addr string) (string, error) {
	addr = strings.ToLower(strings.TrimSpace(addr))
	if addr == "" {
		return "", errors.New(I18n.Sprintf("empty host"))
	}
	if strings.Contains(addr, "://") || strings.ContainsAny(addr, "/ \t") {
		return "", errors.New(I18n.Sprintf("only host or host:port is allowed"))
	}
	return addr, nil
}

// ParseHosts 解析 源=目标 形式的映射，条目之间用逗号、分号或空白分隔。
func ParseHosts(text string) (map[string]string, error) {
	hosts := map[string]string{}
	for _, pair := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		kv := strings.SplitN(pair, "=", 2)
		if len(kv) != 2 {
			return nil, errors.New(I18n.Sprintf("Invalid hosts entry %s: %v", pair, I18n.Sprintf("expect from=to")))
		}
		hosts[kv[0]] = kv[1]
	}
	return NormalizeHosts(hosts)
}

// FormatHosts 把 hosts 映射渲染成 源=目标 形式的文本，条目之间用逗号分隔。
func FormatHosts(hosts map[string]string) string {
	pairs := make([]string, 0, len(hosts))
	for from, to := range hosts {
		pairs = append(pairs, from+"="+to)
	}
	sort.Strings(pairs)
	return strings.Join(pairs, ",")
}

// InitRepoHosts 校验各仓库可选的 hosts 映射。
func InitRepoHosts() error {
	for i := range CONF.Repos {
		if err := initRepoHosts(&CONF.Repos[i]); err != nil {
			return err
		}
	}
	return nil
}

func initRepoHosts(repo *Repo) error {
	if len(repo.Hosts) == 0 {
		return nil
	}
	hosts, err := NormalizeHosts(repo.Hosts)
	if err != nil {
		return errors.New(I18n.Sprintf("Invalid hosts for repository %s: %v", repo.Registry, err))
	}
	repo.Hosts = hosts
	log.Info(I18n.Sprintf("Repository %s using hosts: %s", repo.Registry, FormatHosts(hosts)))
	return nil
}

// we support two cases:
// hub.docker.com/myrepo/img:tag
// https://hub.docker.com/myrepo/img:tag
// hub.docker.com/myrepo/img:tag -> newname:newtag
// hub.docker.com/myrepo/img:tag -> mynewrepo/newname:newtag
// hub.docker.com/myrepo/img:tag -> newhub.docker.com/mynewrepo/newname:newtag
func GenRepoUrl(srcReg string, dstReg string, dstRepo string, rawURL string) (src string, dst string) {

	var rawSrcURL, rawDstURL string
	var rename bool
	if strings.Contains(rawURL, "->") {
		t := strings.Split(rawURL, "->")
		rawSrcURL = t[0]
		rawDstURL = t[1]
		rename = true
	} else {
		rawSrcURL = rawURL
		rawDstURL = rawURL
		rename = false
	}

	if srcReg == "" { //upload mode we keep the original URL
		src = strings.TrimSpace(rawSrcURL)
	}

	rawSrcURL =
		strings.TrimPrefix(
			strings.TrimPrefix(
				strings.TrimPrefix(
					strings.TrimSpace(rawSrcURL), "http://"), "https://"), "/")
	rawDstURL =
		strings.TrimPrefix(
			strings.TrimPrefix(
				strings.TrimPrefix(
					strings.TrimSpace(rawDstURL), "http://"), "https://"), "/")

	segSrcList := strings.Split(rawSrcURL, "/")
	if strings.ContainsAny(segSrcList[0], ".") { // omit the registry
		segSrcList = segSrcList[1:]
	}

	segDstList := strings.Split(rawDstURL, "/")
	if strings.ContainsAny(segDstList[0], ".") {
		segDstList = segDstList[1:]
	}

	if src == "" {
		src = srcReg + "/" + strings.Join(segSrcList, "/")
	}

	if dstRepo != "" {
		if rename {
			if len(segDstList) > 1 {
				dstRepo = "" // override the dest repo
			}
		} else {
			segDstList = segDstList[1:] // remove the old repo
		}
	}

	if dstRepo == "" {
		dst = dstReg + "/" + strings.Join(segDstList, "/")
	} else {
		dst = dstReg + "/" + dstRepo + "/" + strings.Join(segDstList, "/")
	}

	return src, dst
}
