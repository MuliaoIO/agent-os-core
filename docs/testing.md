# 写 Go 测试：等时间的写法

测试里的等待分两种，各有范例，新测试照着写；不要用 `time.After(5*time.Second)` 或 `for … time.Sleep` 轮询来判红绿。CI 的墙钟门（下面最后一节）会拦新加的这类写法。

## 等一件一定会来的事（一帧、一行、一次交接）

Core 自己的测试用 `internal/testutil/hang`，别的模块的测试用 `github.com/MuliaoIO/agent-os-core/testkit/hang`（同一份实现转出来，一个测试二进制里只有一个开关）。完整说明写在 `internal/testutil/hang/hang.go` 顶上。import 时就叫 `hang`，不要起别名：扫描器和墙钟门是按这个名字认合格等法的，起了别名算红（`hang-alias`）。东西到得快还是慢取决于机器，不取决于测试，所以上限只用来发现挂死：到点就 `hang.Fatal`，报一句「没回来」，不拿它判红绿。第一个被判成挂住的等待（上限是满额的那次），会在失败信息后面接上当时全部 goroutine 的栈（goroutine profile，debug=2，最多 1 MiB）。一个测试二进制只打这一次，后面被截短的等待不再打。

- 轮询一个条件：`hang.Until(t, 每次间隔, "在等什么", cond)`。
- 在 `select` 里等 channel：用 `hang.After()`，并且先写 `bound := hang.Bound()`，再把 `bound` 交给 `hang.Fatal`。
- 范例：`transport/drain_test.go`（`hang.Until`、`hang.After` + `hang.Fatal`）、`agentclient/state_test.go`（`hang.Until`）。
- 「这段时间里什么都没发生」这种观察窗不算这一种：窗口本身就是断言。

## 要的是时间本身（超时、重试间隔、到期、退避）

放进 `testing/synctest`：睡眠和计时器走假时间，测试不真等，结果也不受机器忙闲影响。范例：`transport/frame_deadline_test.go`、`transport/callerleft_4485_test.go`（都是 `synctest.Test`）。

## 钟和日期

- 测试里别写死将来的日期：要么用注入的钟，要么拿 `time.Now()` 往后加。
- 注入的钟只要会被用来设真 socket 的期限（`SetDeadline` 一类），就得跟着真钟走，比如取 `time.Now()` 往后一小时再冻住。原因：Go 运行时按真钟判这类期限，写死的起点一过，每次连接都会「已超时」。
- 钟只用在纯逻辑里、不和真钟比的，写死起点没问题。

## 墙钟门：CI 拦新加的赛跑写法

CI 的 lint job 每轮都跑 `.github/ci/wallclock-gate.py`：它用 `tools/wallclockscan` 扫整棵树，只看这次改动新加或改过的测试行（测试文件，加上 `internal/testutil` 和 `testkit` 里只给测试用的帮手；拿 `HEAD^1` 来比；PR 轮比的是 GitHub 合出来的那颗提交）。

- **拦（红）**：
  - `after`：`select` 里收 `time.After(N)`，N 不到 30 s，到点那一支让测试失败；
  - `poll-loop`：手写轮询，自带一个不到 30 s 的期限；
  - `dial-timeout`：拨号期限不到 30 s。
  - `hang-alias`：import hang（`internal/testutil/hang` 或 `testkit/hang`）时起了别的名字，或者用了点导入。它本身不是赛跑，但这一行之后的等法门就认不出来了。
  
  改法见上面两节。
- **只提示（黄）**：其余形状都只提示，不拦。看到提示，照样按上面两节自查。
- **存量**：`.github/ci/wallclock-baseline.tsv` 记着门允许留下的红形状行，Core 从空表起。这张表只许变短。真有不是赛跑、门判错了的行，用 `python3 .github/ci/wallclock-gate.py baseline --write` 重写，然后在新行第 5 列写上为什么留着；第 5 列空着的行，门判红。
- 每一列、每种形状的意思，见 `tools/wallclockscan/main.go` 顶上的说明。
