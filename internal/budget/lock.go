// 高峰锁：默认拦住高峰请求，密码放行，放行有效期到**当前时段切换**为止。
//
// 定位（DESIGN §8.5）：这不是安全机制，是防手滑的钱包护栏。密码明文存在 config.toml，
// 能改配置文件的人就能改密码。它只解决一件事——别在半价时段前十分钟按双倍价把钱花掉。
//
// 三条行为约束：
//  1. 解锁作用域是"当前时段"，不是"今天"。09:30 解锁用到 12:00；14:00 再进高峰要再输一次。
//  2. 输错 3 次本会话放弃，只能等空闲。次数写进账本 Note，事后能看见手滑过几次。
//  3. 非 TTY 一文不给交互入口——否则脚本一个回车就绕过了。唯一例外是显式 --peak-override。
package budget

import (
	"crypto/subtle"
	"time"
)

// MaxUnlockAttempts 是单个会话的解锁尝试上限（DESIGN §8.5.4）。
const MaxUnlockAttempts = 3

// UnlockResult 是解锁尝试的结果。
type UnlockResult int

const (
	UnlockOK      UnlockResult = iota // 密码正确，已放行到 until
	UnlockWrong                       // 密码错误，还有剩余次数
	UnlockBlocked                     // 次数用尽，本会话不再接受解锁
	UnlockNoTTY                       // 非交互环境，拒绝解锁
)

func (r UnlockResult) String() string {
	switch r {
	case UnlockOK:
		return "已解锁"
	case UnlockWrong:
		return "密码不对"
	case UnlockBlocked:
		return "尝试次数用尽"
	case UnlockNoTTY:
		return "非交互环境，不给解锁入口"
	}
	return "未知"
}

// Lock 是高峰锁的会话状态。
//
// 零值不可用；用 NewLock 构造。它只在内存里活一个会话——重启 tw 就要重新输密码，
// 这是刻意的：否则"昨天解过一次"会被无意识继承。
type Lock struct {
	password string
	until    time.Time // 解锁有效期（通常是本次高峰窗口的结束时刻）
	fails    int
	blocked  bool
}

// NewLock 用配置里的密码构造锁。
func NewLock(password string) *Lock {
	return &Lock{password: password}
}

// Active 报告 now 时刻是否处于"已解锁"状态。过期即失效，不需要显式重置。
func (l *Lock) Active(now time.Time) bool {
	return !l.until.IsZero() && now.Before(l.until)
}

// Blocked 报告本会话是否已因输错次数用尽而放弃解锁。
func (l *Lock) Blocked() bool { return l.blocked }

// Fails 返回已输错的次数，用于文案与账本 Note。
func (l *Lock) Fails() int { return l.fails }

// Until 返回解锁有效期，零值表示从未解锁。
func (l *Lock) Until() time.Time { return l.until }

// TryUnlock 用密码尝试解锁，有效期到 until（调用方传当前高峰窗口的结束时刻）。
//
// 密码比较用 constant time，顺手做、成本为零：避免长度或前缀带来的时间侧信道，
// 也让"密码对不对"和"密码几个字符对"在耗时上没有区别。
func (l *Lock) TryUnlock(now time.Time, password string, until time.Time) UnlockResult {
	if l.blocked {
		return UnlockBlocked
	}
	if subtle.ConstantTimeCompare([]byte(password), []byte(l.password)) == 1 {
		l.fails = 0
		l.until = until
		return UnlockOK
	}
	l.fails++
	if l.fails >= MaxUnlockAttempts {
		l.blocked = true
		return UnlockBlocked
	}
	return UnlockWrong
}
