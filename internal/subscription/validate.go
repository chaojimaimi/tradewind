package subscription

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// ProxyStub 只提取校验必需的字段，其余字段（加密方式/密码等）交给内核在启动时校验。
type ProxyStub struct {
	Name string `yaml:"name"`
	Type string `yaml:"type"`
}

// maxValidBodySize 订阅体大小上限 32MiB（批⑩ P2-12，F11）：闸门首行前置——病态
// 超大输入不进 yaml.Unmarshal。fetch 路径另有 16MiB 的读取上限（fetch.go maxSubSize，
// 低于本档）；本闸门主要覆盖本地文件导入路径与未来新读入口。
const maxValidBodySize = 32 << 20

// maxValidProxies 节点数上限 4096（超现行机场数倍的宽松档，R12：报错带明确数值）。
const maxValidProxies = 4096

// Validate 校验订阅体是合法的 clash yaml：体积/节点数在闸门内、可解析、proxies
// 存在且非空、每个节点有非空 name/type（缺 type 的节点会让内核启动期 fatal）。
func Validate(body []byte) error {
	if len(body) > maxValidBodySize {
		return fmt.Errorf("subscription: body too large: %d bytes > %d limit", len(body), maxValidBodySize)
	}
	var doc struct {
		Proxies []ProxyStub `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("subscription: invalid yaml: %w", err)
	}
	if len(doc.Proxies) == 0 {
		return fmt.Errorf("subscription: no proxies found (not a clash subscription?)")
	}
	if len(doc.Proxies) > maxValidProxies {
		return fmt.Errorf("subscription: too many proxies: %d > %d limit", len(doc.Proxies), maxValidProxies)
	}
	for i, p := range doc.Proxies {
		if p.Name == "" {
			return fmt.Errorf("subscription: proxies[%d] missing name", i)
		}
		if p.Type == "" {
			return fmt.Errorf("subscription: proxies[%d] (%s) missing type", i, p.Name)
		}
	}
	return nil
}
