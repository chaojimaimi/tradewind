package app

// testmain_test.go：internal/app 测试二进制的总护栏（2026-12-03 真机事故回填）。
//
// 事故：批⑭ 复现用例 TestTunShutdownPersistenceSegmentTakesMutationLock 直接调
// shutdownSequenceTun 而未打桩，包级缝 tunServiceConfigPath / tunServiceSockPath
// 取生产默认值——开发机上特权服务真实存在、当前 uid 在服务白名单，于是测试里的
// tunStopServiceCore() 对**真服务**发出 Stop，把用户正在用的 root 核停掉（断网；
// 当日 09:22 与 12:14 两次，后者由定向 `go test -run TestTun` 触发）。无核时服务对
// Stop 静默返回 OK，所以此后每次跑测试都在悄悄敲真服务的 socket，不留痕迹。
//
// 护栏 WHY 放 TestMain 而不是逐用例打桩：逐用例打桩靠人记得，漏一个就是上面这样；
// 这里把两个服务缝的**默认值**换成不存在的桩路径——任何用例不显式改写就连不上真服务：
//   - 锚路径不存在 → serviceConfigInstalled()==false → 默认 tunNewClient 直接返回
//     errTunServiceNotInstalled，不拨号（全部生产调用方都经这一处工厂，无旁路）；
//   - socket 路径也不存在 → 纵深一层：某用例把锚指向存在的临时文件却忘了换客户端
//     工厂时，拨号也只能落到不存在的桩路径。
// 需要探「已安装」分支的用例照旧显式改写缝隙（stubTunSeams / pointTunAnchorAt /
// 自行赋值 + t.Cleanup），语义不变；它们的 Cleanup 还原到的是这里的护栏值。
// 钉住护栏的用例：TestServiceSeamsGuardedInTestBinary。

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/service"
)

// testNoServiceDir 刻意不创建的目录：对它下面任何路径的 Stat / Dial 都得 ENOENT。
const testNoServiceDir = "tw-test-no-service"

func TestMain(m *testing.M) {
	tunServiceConfigPath = filepath.Join(os.TempDir(), testNoServiceDir, "service.json")
	tunServiceSockPath = filepath.Join(os.TempDir(), testNoServiceDir, "tradewind-service.sock")
	os.Exit(m.Run())
}

// TestServiceSeamsGuardedInTestBinary 钉住 TestMain 护栏。断言顺序有意：先验两个
// 缝都不是生产默认路径、护栏锚确实不存在——护栏被拆时在第一处断言就红，走不到
// 后面对关停路径的探测（否则本用例自己就会去敲真服务）。
func TestServiceSeamsGuardedInTestBinary(t *testing.T) {
	if tunServiceConfigPath == service.DefaultConfigPath || tunServiceSockPath == service.DefaultSockPath {
		t.Fatalf("service seams point at the real privileged service (config=%q sock=%q); "+
			"TestMain 护栏缺失——测试会停掉真机的 root core", tunServiceConfigPath, tunServiceSockPath)
	}
	if _, err := os.Stat(tunServiceConfigPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat guard anchor %q: %v, want not-exist（护栏目录不得存在）", tunServiceConfigPath, err)
	}
	if serviceConfigInstalled() {
		t.Fatalf("serviceConfigInstalled() = true with the guard anchor %q", tunServiceConfigPath)
	}
	// 默认客户端工厂（此刻无人改写 tunNewClient）必须拒连，而不是拨真 socket
	if _, err := tunNewClient(time.Second); !errors.Is(err, errTunServiceNotInstalled) {
		t.Fatalf("tunNewClient() = %v, want errTunServiceNotInstalled（默认工厂不得拨号）", err)
	}
	// 曾泄漏的那条路径：不打任何桩直接走服务 stop，必须是 no-op
	if err := tunStopServiceCore(); err != nil {
		t.Fatalf("tunStopServiceCore() = %v, want nil no-op under the guard", err)
	}
}
