// Command wallclockscan 粗扫 Go 测试里「靠墙钟判红绿」的写法（#3747），只给候选，不下结论。
//
// 在要扫的仓的根跑。全仓只有这一份扫描器，放在 Core 的 tools/ 下（main 包，不算 Core 的公开 API）；
// 总仓和各组件仓用自己 go.mod 钉的那个 Core 版本，Core 仓自己用 go run ./tools/wallclockscan：
//
//	go run github.com/MuliaoIO/agent-os-core/tools/wallclockscan                  # 扫 ./，TSV 写 stdout，末尾 # 开头的行是每包合计
//	go run github.com/MuliaoIO/agent-os-core/tools/wallclockscan -summary-only    # 只要每包合计
//	go run github.com/MuliaoIO/agent-os-core/tools/wallclockscan internal/mailbox internal/agent   # 只扫这些目录（递归）
//
// 只扫 *_test.go、internal/testutil 和 testkit（只给测试用的帮手，hang 在 testkit/hang），语法层面的粗扫（go/parser，不做类型检查），
// 跳过 web/ 和点开头的目录。候选 ≠ 毛病：每条都要人读上下文判。
// 新测试该怎么写（hang / synctest / 钟和日期）见 docs/testing.md。
//
// # 输出的列（TSV，第一行是表头）
//
//	file     文件路径，按传入的目录原样拼（相对运行时的 cwd，如 internal/mailbox/x_test.go）
//	line     行号
//	func     所在的函数：函数名，方法是 Recv.Name；包级声明里是 (pkg-level)
//	pattern  命中的模式，见下表
//	snippet  这一行的源码
//	dur_ms   能静态算出来的期限（毫秒，包级常量会展开；hang.Bound() / hang.Full 按 hang.Full 算）；-1 = 算不出；空 = 该模式没有期限
//	bubble   1 = 这一行在 testing/synctest 的泡里（睡眠 / 计时器是假时间，通常不是问题）
//	hint     脚本的初判：C(bubble) = 在泡里（deadline / fixed-future / frozen-clock 三种在泡里也不标）；
//	         C(frozen) = 冻住的钟；E(日期,天数) = 写死的将来日期（还有多少天）；
//	         wait-helper / dur-arg 行写 helper=<函数名>；after / poll-loop 的写法见下面模式表；其余留空给人判
//
// 末尾 # 开头的行是每包合计（只列有候选行的包）：包 / 总数 / 各模式条数 / 该包里 hang.* 的用法数
// （认可写法，不算候选，只单数一下，看清理进度）。
//
// # 模式
//
//	sleep         time.Sleep（在 for 循环里的并进 poll-loop，不单列）
//	poll-loop     for（不含 for range）循环里带 time.Sleep / runtime.Gosched：手写轮询。dur_ms 是循环自己的期限
//	              （time.Now().Before / After(x)、time.Until(x)，x 是本函数里的 time.Now().Add(d)；或 time.Since(…) 和 d 比），
//	              几处取最短；读不出 -1，循环里没有期限 -2（打印为空）。hint 写 every=<睡多久 ms> 或 every=gosched
//	after         time.After(。hint 写 on-timeout=fail（select 里收它的那一支调了 Fatal / Error / FailNow / panic：
//	              等一件该来的事，到点算红）或 on-timeout=go-on（到点往下走：观察窗、轮询节拍）；
//	              认 case <-time.After(d) 和同一函数里 x := time.After(d) 再 case <-x，别的写法不标
//	timer         time.NewTimer / NewTicker / Tick / AfterFunc
//	now+d         time.Now().Add(…)（拿来当期限或造 fixture 都在内）
//	deadline      SetDeadline / SetReadDeadline / SetWriteDeadline / context.WithDeadline
//	ctx-timeout   context.WithTimeout，期限 < 60 s 或算不出
//	dial-timeout  net.DialTimeout / agentaddr.DialUnix，期限 < 30 s 或算不出：拨一个在听的 socket 本该立刻成，短期限到点只说明进程没被调度上
//	elapsed       time.Since / time.Until（不看后面有没有比较，一律记；量耗时再比大小的才是毛病）
//	wait-helper   名字像 waitFor / eventually / poll / await 的调用（不含 hang.* 和 .Wait()）
//	dur-arg       名字像 fastWait / promptWait / withTimeout 的调用，带 <=30 s 的字面期限（上面几种没抓到的）
//	dur-field     结构体字段 / 键名（名字匹配比这几个词宽，见 budgetName）像 Timeout / Grace / Budget / Window 的 <=30 s 字面期限（多半是给生产代码的参数）
//	dur-var       名字匹配 budgetName（deadline / timeout / budget / wait / grace …）的变量或常量赋成 <=30 s 的字面期限
//	frozen-clock  无参、只 return 一个固定时间的 func() time.Time（注入的冻住的钟）
//	hang-alias    import hang（Core 的 internal/testutil/hang 或 testkit/hang）时起了别的名字或用点导入：合格的等法按名字 hang 认
//	fixed-future  写死在今天之后的日期（time.Date / time.Unix / 字符串里的 yyyy-mm-dd）
//	socket-wait   在 for 循环里、或交给 wait-helper 的 func 字面量里 os.Stat / os.Lstat 一个 socket
//	              （同一处带 os.ModeSocket，或 Stat 的路径名里有 sock）：拿「socket 文件出现了」当「就绪」。
//	              文件在 bind 时就有，listen 之后才连得上，进程停在两步之间时随后的 dial 被拒（#4034）；
//	              就绪要判「能连上」。hint 写 dial-in-file = 同文件里有 Dial 调用（多半随后就拨），要人核
//
// # A/B/C/D/E 是人判的，脚本不出
//
// 清理时人对每一行下的判（#3747 的 TSV 里单加的一列），脚本只给候选：
//
//	A  赛跑：红绿取决于「真时间够不够」，要改。等一定会来的事件换 testkit/hang（github.com/MuliaoIO/agent-os-core/testkit/hang），要假时间进 testing/synctest
//	B  挂死探测：上限 ≥ 30 s、到点 Fatal，不决定红绿，不用改（多数已是 hang）
//	C  测期限本身：泡里的虚拟时间、冻住 / 注入的钟、Chtimes 造 mtime，不和真钟比
//	D  不是毛病：生产参数、fixture 名、让出 CPU、观察窗等
//	E  定时炸弹：写死的将来日期且和真钟比，到那天会变红
//
// hint 里的 C / E 只是初判。E 尤其宽：注入钟的起点也会被标 E，要读上下文看它到底和不和真钟比。
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type row struct {
	file   string
	line   int
	fn     string
	pat    string
	snip   string
	durMS  float64
	bubble bool
	hint   string
}

const (
	durUnknown = -1
	durNone    = -2
	// hangFullMS 是 hang.Full 的毫秒数：hang.Bound() / hang.Full 当期限的，算作挂死上限。
	// 写成常量、不 import hang：扫描器不是测试代码，不该依赖只给测试用的包
	// （testkit 那份尤其不行：Core 不 require testkit）。main_test.go 核它和 hang.Full 相等。
	hangFullMS = 60000
)

var (
	waitName   = regexp.MustCompile(`^(wait|await|eventually|mustEventually|poll|liveWait|until)([A-Z_0-9]|$)|^(Eventually|WaitFor|Await)`)
	budgetName = regexp.MustCompile(`(?i)(wait|within|timeout|deadline|budget|grace|bound|expire|until|ttl|window|slow|stall|hold|delay|interval|period)`)
	dateInStr  = regexp.MustCompile(`\b(20[2-9][0-9])-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])`)
	today      = time.Now()
	timeUnitMS = map[string]float64{"Nanosecond": 1e-6, "Microsecond": 1e-3, "Millisecond": 1, "Second": 1000, "Minute": 60000, "Hour": 3600000}
)

// pkgInfo 是一个目录里的包级常量 / 变量表，用来把 `testWait` 这类名字算成毫秒。
type pkgInfo struct {
	consts map[string]ast.Expr
	// bubbleOnly：包里只在泡里用到的具名函数（见 packageBubbleOnly）
	bubbleOnly map[string]bool
}

func main() {
	summaryOnly := flag.Bool("summary-only", false, "只打每包合计")
	flag.Parse()
	roots := flag.Args()
	if len(roots) == 0 {
		roots = []string{"."}
	}
	dirs := map[string]bool{}
	for _, r := range roots {
		filepath.WalkDir(r, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				n := d.Name()
				if n == "node_modules" || n == "vendor" || n == ".git" || n == "web" || (strings.HasPrefix(n, ".") && n != "." && n != "..") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(p, ".go") {
				dirs[filepath.Dir(p)] = true
			}
			return nil
		})
	}
	var dl []string
	for d := range dirs {
		dl = append(dl, d)
	}
	sort.Strings(dl)

	var rows []row
	hangUses := map[string]int{}
	for _, d := range dl {
		r, h := scanDir(d)
		rows = append(rows, r...)
		if h > 0 {
			hangUses[d] = h
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].file != rows[j].file {
			return rows[i].file < rows[j].file
		}
		return rows[i].line < rows[j].line
	})
	if !*summaryOnly {
		fmt.Println("file\tline\tfunc\tpattern\tsnippet\tdur_ms\tbubble\thint")
		for _, r := range rows {
			dur := ""
			switch {
			case r.durMS == durNone:
			case r.durMS == durUnknown:
				dur = "-1"
			default:
				dur = strconv.FormatFloat(r.durMS, 'f', -1, 64)
			}
			b := "0"
			if r.bubble {
				b = "1"
			}
			fmt.Printf("%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n", r.file, r.line, r.fn, r.pat, r.snip, dur, b, r.hint)
		}
	}
	per := map[string]map[string]int{}
	for _, r := range rows {
		d := filepath.Dir(r.file)
		if per[d] == nil {
			per[d] = map[string]int{}
		}
		per[d]["total"]++
		per[d][r.pat]++
	}
	var pk []string
	for d := range per {
		pk = append(pk, d)
	}
	sort.Strings(pk)
	total := 0
	fmt.Println("#package\ttotal\tby-pattern\thang-uses")
	for _, d := range pk {
		var parts, ks []string
		for k := range per[d] {
			if k != "total" {
				ks = append(ks, k)
			}
		}
		sort.Strings(ks)
		for _, k := range ks {
			parts = append(parts, fmt.Sprintf("%s=%d", k, per[d][k]))
		}
		fmt.Printf("#%s\t%d\t%s\t%d\n", d, per[d]["total"], strings.Join(parts, " "), hangUses[d])
		total += per[d]["total"]
	}
	fmt.Printf("#ALL\t%d\t\t\n", total)
}

func scanDir(dir string) ([]row, int) {
	fset := token.NewFileSet()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0
	}
	pi := &pkgInfo{consts: map[string]ast.Expr{}}
	type pf struct {
		path string
		f    *ast.File
		src  []byte
		scan bool
	}
	var files []pf
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		src, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		f, err := parser.ParseFile(fset, p, src, 0)
		if err != nil {
			continue
		}
		scan := strings.HasSuffix(e.Name(), "_test.go") || testHelperDir(dir)
		files = append(files, pf{p, f, src, scan})
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || (g.Tok != token.CONST && g.Tok != token.VAR) {
				continue
			}
			for _, sp := range g.Specs {
				vs := sp.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if i < len(vs.Values) {
						pi.consts[n.Name] = vs.Values[i]
					}
				}
			}
		}
	}
	var asts []*ast.File
	for _, f := range files {
		asts = append(asts, f.f)
	}
	pi.bubbleOnly = packageBubbleOnly(asts)
	var rows []row
	hang := 0
	for _, f := range files {
		if !f.scan {
			continue
		}
		s := &scanner{fset: fset, pi: pi, path: f.path, f: f.f, lines: strings.Split(string(f.src), "\n")}
		s.run()
		rows = append(rows, s.rows...)
		hang += s.hang
	}
	return rows, hang
}

type scanner struct {
	fset  *token.FileSet
	pi    *pkgInfo
	lines []string
	path  string
	f     *ast.File
	rows  []row
	hang  int

	bubbleRanges [][2]token.Pos
	bubbleFuncs  map[string]bool
	seen         map[string]bool      // line:pat 去重
	afterHint    map[token.Pos]string // time.After 调用 → on-timeout=fail / go-on（见 markAfters）
	dials        bool                 // 这个文件里有 Dial 调用（socket-wait 的 hint）
}

func (s *scanner) line(p token.Pos) int { return s.fset.Position(p).Line }

func (s *scanner) snippet(p token.Pos) string {
	ln := s.line(p)
	if ln-1 >= len(s.lines) {
		return ""
	}
	t := strings.ReplaceAll(strings.TrimSpace(s.lines[ln-1]), "\t", " ")
	if r := []rune(t); len(r) > 110 {
		t = string(r[:110])
	}
	return t
}

func isSel(e ast.Expr, pkg, name string) bool {
	se, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := se.X.(*ast.Ident)
	return ok && id.Name == pkg && se.Sel.Name == name
}

func (s *scanner) inBubble(p token.Pos, fn string) bool {
	base := fn
	if i := strings.LastIndex(fn, "."); i >= 0 {
		base = fn[i+1:]
	}
	if s.bubbleFuncs[base] {
		return true
	}
	for _, r := range s.bubbleRanges {
		if p >= r[0] && p <= r[1] {
			return true
		}
	}
	return false
}

func (s *scanner) add(p token.Pos, fn, pat string, dur float64, hint string) {
	ln := s.line(p)
	key := fmt.Sprintf("%d:%s", ln, pat)
	if s.seen[key] {
		return
	}
	s.seen[key] = true
	b := s.inBubble(p, fn)
	// 真 socket 的读写期限是墙钟，泡管不到，所以 deadline 不自动判 C
	if b && hint == "" && pat != "fixed-future" && pat != "frozen-clock" && pat != "deadline" {
		hint = "C(bubble)"
	}
	s.rows = append(s.rows, row{file: s.path, line: ln, fn: fn, pat: pat, snip: s.snippet(p), durMS: dur, bubble: b, hint: hint})
}

func (s *scanner) run() {
	s.seen = map[string]bool{}
	s.bubbleFuncs = map[string]bool{}
	// 合格的等法是按名字 hang 认的（这里的 hang.* 和墙钟门的「这行自己调 hang.*」），
	// 换个名字 import 就认不出来：两份 hang（Core 的 internal、testkit 那份转出）都只许叫 hang。
	for _, im := range s.f.Imports {
		if isHangPath(strings.Trim(im.Path.Value, "`\"")) && im.Name != nil && im.Name.Name != "hang" {
			s.add(im.Pos(), "(pkg-level)", "hang-alias", durNone, "")
		}
	}
	// 先找泡：synctest.Test / synctest.Run 的 func 字面量参数，或把具名函数传进去。
	ast.Inspect(s.f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if isSel(c.Fun, "synctest", "Test") || isSel(c.Fun, "synctest", "Run") {
			for _, a := range c.Args {
				switch v := a.(type) {
				case *ast.FuncLit:
					s.bubbleRanges = append(s.bubbleRanges, [2]token.Pos{v.Pos(), v.End()})
				case *ast.Ident:
					s.bubbleFuncs[v.Name] = true
				}
			}
		}
		return true
	})
	for name := range s.pi.bubbleOnly {
		s.bubbleFuncs[name] = true
	}
	ast.Inspect(s.f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && dialName.MatchString(callName(c)) {
			s.dials = true
		}
		return !s.dials
	})
	s.markAfters()
	defer s.dropDurDup()
	for _, d := range s.f.Decls {
		switch v := d.(type) {
		case *ast.FuncDecl:
			if v.Body == nil {
				continue
			}
			name := v.Name.Name
			if v.Recv != nil && len(v.Recv.List) > 0 {
				name = recvName(v.Recv.List[0].Type) + "." + name
			}
			s.visit(v.Body, nil, nil, name, map[string]ast.Expr{})
		case *ast.GenDecl:
			s.visit(v, nil, nil, "(pkg-level)", map[string]ast.Expr{})
		}
	}
}

// dropDurDup：dur-* 行所在行已有别的模式就不再单列。
func (s *scanner) dropDurDup() {
	has := map[int]bool{}
	for _, r := range s.rows {
		if !strings.HasPrefix(r.pat, "dur-") {
			has[r.line] = true
		}
	}
	var out []row
	for _, r := range s.rows {
		if strings.HasPrefix(r.pat, "dur-") && has[r.line] {
			continue
		}
		out = append(out, r)
	}
	s.rows = out
}

// shortDur：表达式里带 time.<单位>，且能算出 0 < d <= 30 s。
func (s *scanner) shortDur(e ast.Expr, locals map[string]ast.Expr) (float64, bool) {
	hasUnit := false
	ast.Inspect(e, func(n ast.Node) bool {
		if se, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := se.X.(*ast.Ident); ok && id.Name == "time" {
				if _, ok := timeUnitMS[se.Sel.Name]; ok {
					hasUnit = true
				}
			}
		}
		return true
	})
	if !hasUnit {
		return 0, false
	}
	d := s.eval(e, locals, 0)
	if d <= 0 || d > 30000 {
		return 0, false
	}
	return d, true
}

func recvName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.StarExpr:
		return recvName(v.X)
	case *ast.Ident:
		return v.Name
	case *ast.IndexExpr:
		return recvName(v.X)
	}
	return "?"
}

// visit 递归遍历；loop 是最近的外层 for（函数字面量切断它），parent 是直接父节点。
func (s *scanner) visit(n, parent ast.Node, loop *ast.ForStmt, fn string, locals map[string]ast.Expr) {
	switch v := n.(type) {
	case *ast.FuncLit:
		loop = nil
		s.frozenClock(v, fn)
	case *ast.ForStmt:
		loop = v
	case *ast.AssignStmt:
		if len(v.Lhs) == len(v.Rhs) {
			for i, l := range v.Lhs {
				name := ""
				switch x := l.(type) {
				case *ast.Ident:
					name = x.Name
					if v.Tok == token.DEFINE {
						locals[x.Name] = v.Rhs[i]
					}
				case *ast.SelectorExpr:
					name = x.Sel.Name
				}
				if name != "" && budgetName.MatchString(name) {
					if d, ok := s.shortDur(v.Rhs[i], locals); ok {
						s.add(v.Pos(), fn, "dur-var", d, "")
					}
				}
			}
		}
	case *ast.ValueSpec:
		for i, nm := range v.Names {
			if i < len(v.Values) {
				locals[nm.Name] = v.Values[i]
				if budgetName.MatchString(nm.Name) {
					if d, ok := s.shortDur(v.Values[i], locals); ok {
						s.add(v.Pos(), fn, "dur-var", d, "")
					}
				}
			}
		}
	case *ast.KeyValueExpr:
		if id, ok := v.Key.(*ast.Ident); ok && budgetName.MatchString(id.Name) {
			if d, ok := s.shortDur(v.Value, locals); ok {
				s.add(v.Pos(), fn, "dur-field", d, "")
			}
		}
	case *ast.BasicLit:
		s.strDate(v, fn)
	case *ast.CallExpr:
		s.call(v, fn, locals, parent, loop)
	}
	ast.Inspect(n, func(c ast.Node) bool {
		if c == nil {
			return false
		}
		if c == n {
			return true
		}
		s.visit(c, n, loop, fn, locals)
		return false
	})
}

func (s *scanner) call(c *ast.CallExpr, fn string, locals map[string]ast.Expr, parent ast.Node, loop *ast.ForStmt) {
	switch {
	case isSel(c.Fun, "os", "Stat"), isSel(c.Fun, "os", "Lstat"):
		if loop != nil && statsSocket(loop, c) {
			s.add(c.Pos(), fn, "socket-wait", durNone, s.socketHint())
		}
	case isSel(c.Fun, "time", "Sleep"):
		d := s.evalArg(c, 0, locals)
		if loop != nil {
			s.add(loop.Pos(), fn, "poll-loop", s.loopDeadline(loop, locals), fmt.Sprintf("every=%g", d))
			return
		}
		s.add(c.Pos(), fn, "sleep", d, "")
	case isSel(c.Fun, "runtime", "Gosched"):
		if loop != nil {
			s.add(loop.Pos(), fn, "poll-loop", s.loopDeadline(loop, locals), "every=gosched")
		}
	case isSel(c.Fun, "time", "After"):
		s.add(c.Pos(), fn, "after", s.evalArg(c, 0, locals), s.afterHint[c.Pos()])
	case isSel(c.Fun, "time", "NewTimer"), isSel(c.Fun, "time", "NewTicker"), isSel(c.Fun, "time", "Tick"), isSel(c.Fun, "time", "AfterFunc"):
		s.add(c.Pos(), fn, "timer", s.evalArg(c, 0, locals), "")
	case isSel(c.Fun, "time", "Since"), isSel(c.Fun, "time", "Until"):
		s.add(c.Pos(), fn, "elapsed", durNone, "")
	case isSel(c.Fun, "context", "WithTimeout"):
		d := s.evalArg(c, 1, locals)
		if d == durUnknown || d < 60000 {
			s.add(c.Pos(), fn, "ctx-timeout", d, "")
		}
	case isSel(c.Fun, "net", "DialTimeout"), isSel(c.Fun, "agentaddr", "DialUnix"):
		arg := 2 // net.DialTimeout(network, addr, d); agentaddr.DialUnix(path, d)
		if isSel(c.Fun, "agentaddr", "DialUnix") {
			arg = 1
		}
		if d := s.evalArg(c, arg, locals); d == durUnknown || d < 30000 {
			s.add(c.Pos(), fn, "dial-timeout", d, "")
		}
	case isSel(c.Fun, "context", "WithDeadline"):
		s.add(c.Pos(), fn, "deadline", s.nowAddDur(c, 1, locals), "")
	case isSel(c.Fun, "time", "Date"):
		s.fixedDate(c, fn, locals)
	case isSel(c.Fun, "time", "Unix"), isSel(c.Fun, "time", "UnixMilli"):
		s.fixedUnix(c, fn, locals)
	default:
		if se, ok := c.Fun.(*ast.SelectorExpr); ok {
			switch se.Sel.Name {
			case "SetDeadline", "SetReadDeadline", "SetWriteDeadline":
				if len(c.Args) == 1 {
					if cl, ok := c.Args[0].(*ast.CompositeLit); ok && len(cl.Elts) == 0 {
						return // time.Time{} = 清掉期限
					}
					s.add(c.Pos(), fn, "deadline", s.nowAddDur(c, 0, locals), "")
				}
				return
			case "Add":
				if inner, ok := se.X.(*ast.CallExpr); ok && isSel(inner.Fun, "time", "Now") {
					if p, ok := parent.(*ast.CallExpr); ok {
						if pse, ok := p.Fun.(*ast.SelectorExpr); ok && strings.HasPrefix(pse.Sel.Name, "Set") && strings.HasSuffix(pse.Sel.Name, "Deadline") {
							return // 已由 deadline 记
						}
						if isSel(p.Fun, "context", "WithDeadline") {
							return
						}
					}
					s.add(c.Pos(), fn, "now+d", s.evalArg(c, 0, locals), "")
				}
				return
			}
		}
		name := ""
		switch f := c.Fun.(type) {
		case *ast.Ident:
			name = f.Name
		case *ast.SelectorExpr:
			if id, ok := f.X.(*ast.Ident); ok {
				if id.Name == "hang" {
					s.hang++
					return
				}
				if id.Name == "synctest" {
					return
				}
			}
			name = f.Sel.Name
		}
		if name != "" && !waitName.MatchString(name) && budgetName.MatchString(name) {
			for i := range c.Args {
				if d, ok := s.shortDur(c.Args[i], locals); ok {
					s.add(c.Pos(), fn, "dur-arg", d, "helper="+name)
					break
				}
			}
		}
		if name != "" && waitName.MatchString(name) {
			dur := float64(durNone)
			for i := range c.Args {
				if d := s.eval(c.Args[i], locals, 0); d >= 0 {
					dur = d
					break
				}
			}
			s.add(c.Pos(), fn, "wait-helper", dur, "helper="+name)
			for _, a := range c.Args {
				lit, ok := a.(*ast.FuncLit)
				if !ok {
					continue
				}
				ast.Inspect(lit, func(n ast.Node) bool {
					if st, ok := n.(*ast.CallExpr); ok && (isSel(st.Fun, "os", "Stat") || isSel(st.Fun, "os", "Lstat")) && statsSocket(lit, st) {
						s.add(st.Pos(), fn, "socket-wait", durNone, s.socketHint())
					}
					return true
				})
			}
		}
	}
}

var (
	dialName = regexp.MustCompile(`^(Dial|dial)`)
	sockName = regexp.MustCompile(`(?i)sock`)
)

// callName：调用的函数名（pkg.Name / recv.Name 只取 Name）。
func callName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// statsSocket：stat 的是一个 socket——scope（循环 / 谓词）里比了 os.ModeSocket，
// 或 Stat 的路径表达式里有名字带 sock 的标识符。
func statsSocket(scope ast.Node, stat *ast.CallExpr) bool {
	mode := false
	ast.Inspect(scope, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok && isSel(e, "os", "ModeSocket") {
			mode = true
		}
		return !mode
	})
	if mode || len(stat.Args) == 0 {
		return mode
	}
	named := false
	ast.Inspect(stat.Args[0], func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Ident:
			named = named || sockName.MatchString(v.Name)
		case *ast.BasicLit:
			named = named || sockName.MatchString(v.Value)
		}
		return !named
	})
	return named
}

func (s *scanner) socketHint() string {
	if s.dials {
		return "dial-in-file"
	}
	return ""
}

// nowAddDur 取 SetDeadline(time.Now().Add(x)) 里的 x；不是这个形状返回 -1。
func (s *scanner) nowAddDur(c *ast.CallExpr, i int, locals map[string]ast.Expr) float64 {
	if i >= len(c.Args) {
		return durUnknown
	}
	if a, ok := c.Args[i].(*ast.CallExpr); ok {
		if se, ok := a.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "Add" {
			if inner, ok := se.X.(*ast.CallExpr); ok && isSel(inner.Fun, "time", "Now") && len(a.Args) == 1 {
				return s.eval(a.Args[0], locals, 0)
			}
		}
	}
	return durUnknown
}

func (s *scanner) evalArg(c *ast.CallExpr, i int, locals map[string]ast.Expr) float64 {
	if i >= len(c.Args) {
		return durUnknown
	}
	return s.eval(c.Args[i], locals, 0)
}

func (s *scanner) eval(e ast.Expr, locals map[string]ast.Expr, depth int) float64 {
	v, ok := s.evalNum(e, locals, depth)
	if !ok {
		return durUnknown
	}
	return v
}

// evalNum 把期限表达式算成毫秒（纯整数当原值）；算不出返回 false。
func (s *scanner) evalNum(e ast.Expr, locals map[string]ast.Expr, depth int) (float64, bool) {
	if depth > 8 {
		return 0, false
	}
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind == token.INT {
			n, err := strconv.ParseInt(strings.ReplaceAll(v.Value, "_", ""), 0, 64)
			return float64(n), err == nil
		}
		if v.Kind == token.FLOAT {
			n, err := strconv.ParseFloat(strings.ReplaceAll(v.Value, "_", ""), 64)
			return n, err == nil
		}
	case *ast.ParenExpr:
		return s.evalNum(v.X, locals, depth+1)
	case *ast.UnaryExpr:
		x, ok := s.evalNum(v.X, locals, depth+1)
		if v.Op == token.SUB {
			return -x, ok
		}
		return x, ok && v.Op == token.ADD
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok && id.Name == "time" {
			if u, ok := timeUnitMS[v.Sel.Name]; ok {
				return u, true
			}
		}
		if isSel(v, "hang", "Full") {
			return hangFullMS, true
		}
	case *ast.Ident:
		if x, ok := locals[v.Name]; ok {
			return s.evalNum(x, locals, depth+1)
		}
		if x, ok := s.pi.consts[v.Name]; ok {
			return s.evalNum(x, map[string]ast.Expr{}, depth+1)
		}
	case *ast.CallExpr:
		// hang.Bound() 是挂死上限（hang.Full，绊过之后 1 s），按 Full 算：它不是赛跑的期限。
		if len(v.Args) == 0 && isSel(v.Fun, "hang", "Bound") {
			return hangFullMS, true
		}
		if len(v.Args) == 1 {
			switch f := v.Fun.(type) {
			case *ast.SelectorExpr:
				if isSel(f, "time", "Duration") {
					return s.evalNum(v.Args[0], locals, depth+1)
				}
			case *ast.Ident:
				switch f.Name {
				case "int", "int64", "float64", "int32":
					return s.evalNum(v.Args[0], locals, depth+1)
				}
			}
		}
	case *ast.BinaryExpr:
		x, ok1 := s.evalNum(v.X, locals, depth+1)
		y, ok2 := s.evalNum(v.Y, locals, depth+1)
		if !ok1 || !ok2 {
			return 0, false
		}
		switch v.Op {
		case token.MUL:
			return x * y, true
		case token.ADD:
			return x + y, true
		case token.SUB:
			return x - y, true
		case token.QUO:
			if y != 0 {
				return x / y, true
			}
		}
	}
	return 0, false
}

func (s *scanner) evalInt(e ast.Expr, locals map[string]ast.Expr) (int64, bool) {
	v, ok := s.evalNum(e, locals, 0)
	return int64(v), ok
}

func futureHint(t time.Time) string {
	if !t.After(today) {
		return ""
	}
	return fmt.Sprintf("E(%s,%dd)", t.UTC().Format("2006-01-02"), int(t.Sub(today).Hours()/24))
}

func (s *scanner) fixedDate(c *ast.CallExpr, fn string, locals map[string]ast.Expr) {
	if len(c.Args) < 3 {
		return
	}
	y, ok1 := s.evalInt(c.Args[0], locals)
	m, ok2 := s.evalInt(c.Args[1], locals)
	d, ok3 := s.evalInt(c.Args[2], locals)
	if !ok1 || !ok2 || !ok3 {
		return
	}
	if h := futureHint(time.Date(int(y), time.Month(m), int(d), 0, 0, 0, 0, time.UTC)); h != "" {
		s.add(c.Pos(), fn, "fixed-future", durNone, h)
	}
}

func (s *scanner) fixedUnix(c *ast.CallExpr, fn string, locals map[string]ast.Expr) {
	if len(c.Args) < 1 {
		return
	}
	n, ok := s.evalInt(c.Args[0], locals)
	if !ok || n < 1_000_000_000 { // 太小的是偏移 / 序号，不是日历时间
		return
	}
	t := time.Unix(n, 0)
	if isSel(c.Fun, "time", "UnixMilli") {
		t = time.UnixMilli(n)
	}
	if h := futureHint(t); h != "" {
		s.add(c.Pos(), fn, "fixed-future", durNone, h)
	}
}

func (s *scanner) strDate(b *ast.BasicLit, fn string) {
	if b.Kind != token.STRING {
		return
	}
	m := dateInStr.FindStringSubmatch(b.Value)
	if m == nil {
		return
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	if h := futureHint(time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)); h != "" {
		s.add(b.Pos(), fn, "fixed-future", durNone, h)
	}
}

// frozenClock：无参、只 return 一个值、不碰 time.Now 的 func() time.Time。
func (s *scanner) frozenClock(fl *ast.FuncLit, fn string) {
	if fl.Type.Params != nil && len(fl.Type.Params.List) > 0 {
		return
	}
	if fl.Type.Results == nil || len(fl.Type.Results.List) != 1 || len(fl.Body.List) != 1 {
		return
	}
	if !isSel(fl.Type.Results.List[0].Type, "time", "Time") {
		return
	}
	ret, ok := fl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return
	}
	uses := false
	ast.Inspect(ret.Results[0], func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && isSel(c.Fun, "time", "Now") {
			uses = true
		}
		return true
	})
	if !uses {
		s.add(fl.Pos(), fn, "frozen-clock", durNone, "C(frozen)")
	}
}

// isHangPath: an import path of hang, the bounded wait tests use: Core's
// own (internal/testutil/hang, and the copies that still carry its name)
// or the testkit module's, which hands Core's on.
func isHangPath(p string) bool {
	return strings.HasSuffix(p, "/internal/testutil/hang") || p == "github.com/MuliaoIO/agent-os-core/testkit/hang"
}

// testHelperDir: a directory whose non-test files are test code too, and
// are scanned as such: internal/testutil, and Core's testkit module (the
// helpers component tests import, hang among them), wherever it sits.
func testHelperDir(dir string) bool {
	d := "/" + filepath.ToSlash(dir) + "/"
	return strings.Contains(d, "/internal/testutil/") || strings.Contains(d, "/testkit/")
}

// failCall：到点那一支里让测试失败的调用（t.Fatal / Error / FailNow、hang.Fatal、panic）。
func failCall(body []ast.Stmt) bool {
	fail := false
	for _, st := range body {
		ast.Inspect(st, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return !fail
			}
			switch f := c.Fun.(type) {
			case *ast.SelectorExpr:
				switch f.Sel.Name {
				case "Fatal", "Fatalf", "Error", "Errorf", "Fail", "FailNow":
					fail = true
				}
			case *ast.Ident:
				fail = fail || f.Name == "panic"
			}
			return !fail
		})
	}
	return fail
}

// markAfters：select 里收 time.After 的那一支，到点是让测试失败（on-timeout=fail，等一件该来的事），
// 还是往下走（on-timeout=go-on：观察窗、轮询节拍）。认两种写法：case <-time.After(d)，以及
// 同一个函数里 x := time.After(d) 再 case <-x。别的（传给 helper、放进结构体）不标。
func (s *scanner) markAfters() {
	s.afterHint = map[token.Pos]string{}
	recv := func(cc *ast.CommClause) ast.Expr {
		var e ast.Expr
		switch v := cc.Comm.(type) {
		case *ast.ExprStmt:
			e = v.X
		case *ast.AssignStmt:
			if len(v.Rhs) == 1 {
				e = v.Rhs[0]
			}
		}
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.ARROW {
			return u.X
		}
		return nil
	}
	verdict := func(fail bool) string {
		if fail {
			return "on-timeout=fail"
		}
		return "on-timeout=go-on"
	}
	for _, d := range s.f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		byName := map[string]bool{} // 变量名 → 有一支收它时失败
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			cc, ok := n.(*ast.CommClause)
			if !ok {
				return true
			}
			switch x := recv(cc).(type) {
			case *ast.CallExpr:
				if isSel(x.Fun, "time", "After") {
					s.afterHint[x.Pos()] = verdict(failCall(cc.Body))
				}
			case *ast.Ident:
				byName[x.Name] = byName[x.Name] || failCall(cc.Body)
			}
			return true
		})
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != len(as.Rhs) {
				return true
			}
			for i, l := range as.Lhs {
				id, ok := l.(*ast.Ident)
				c, ok2 := as.Rhs[i].(*ast.CallExpr)
				if !ok || !ok2 || !isSel(c.Fun, "time", "After") {
					continue
				}
				if f, seen := byName[id.Name]; seen {
					s.afterHint[c.Pos()] = verdict(f)
				}
			}
			return true
		})
	}
}

// loopDeadline：轮询循环自己的期限（毫秒）。认 time.Now().Before / After(x)、time.Until(x)
// （x 是本函数里的 time.Now().Add(d)），以及 time.Since(…) 和 d 比大小。找到几处取最短；
// 找到了但算不出 → durUnknown；循环里没有期限（只靠 go test -timeout 兜底）→ durNone。
func (s *scanner) loopDeadline(loop *ast.ForStmt, locals map[string]ast.Expr) float64 {
	best, found := float64(durNone), false
	take := func(d float64) {
		if !found || (d >= 0 && (best < 0 || d < best)) {
			best = d
		}
		found = true
	}
	fromVar := func(e ast.Expr) float64 {
		id, ok := e.(*ast.Ident)
		if !ok {
			return durUnknown
		}
		x, ok := locals[id.Name]
		if !ok {
			return durUnknown
		}
		if c, ok := x.(*ast.CallExpr); ok {
			if se, ok := c.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "Add" && len(c.Args) == 1 {
				if inner, ok := se.X.(*ast.CallExpr); ok && isSel(inner.Fun, "time", "Now") {
					return s.eval(c.Args[0], locals, 0)
				}
			}
		}
		return durUnknown
	}
	isNowCall := func(e ast.Expr) bool {
		c, ok := e.(*ast.CallExpr)
		return ok && isSel(c.Fun, "time", "Now")
	}
	ast.Inspect(loop, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if se, ok := v.Fun.(*ast.SelectorExpr); ok && (se.Sel.Name == "Before" || se.Sel.Name == "After") && isNowCall(se.X) && len(v.Args) == 1 {
				take(fromVar(v.Args[0]))
			}
			if isSel(v.Fun, "time", "Until") && len(v.Args) == 1 {
				take(fromVar(v.Args[0]))
			}
		case *ast.BinaryExpr:
			for _, pair := range [][2]ast.Expr{{v.X, v.Y}, {v.Y, v.X}} {
				if c, ok := pair[0].(*ast.CallExpr); ok && isSel(c.Fun, "time", "Since") {
					take(s.eval(pair[1], locals, 0))
				}
			}
		}
		return true
	})
	return best
}

// bubbleOf：一个文件里 synctest.Test / synctest.Run 的 func 字面量参数（范围），和直接传进去的具名函数。
func bubbleOf(f *ast.File) (ranges [][2]token.Pos, passed map[string]bool) {
	passed = map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || !(isSel(c.Fun, "synctest", "Test") || isSel(c.Fun, "synctest", "Run")) {
			return true
		}
		for _, a := range c.Args {
			switch v := a.(type) {
			case *ast.FuncLit:
				ranges = append(ranges, [2]token.Pos{v.Pos(), v.End()})
			case *ast.Ident:
				passed[v.Name] = true
			}
		}
		return true
	})
	return ranges, passed
}

// packageBubbleOnly：包里（同一个目录的全部 .go 文件，测试和非测试）没导出的具名函数（不含方法），
// 凡是用到它的地方都在泡里——synctest 的 func 字面量里、直接传给 synctest.Test，或在另一个
// 只在泡里用的函数里——它的函数体也算泡里。例：synctest.Test(t, func(t *testing.T) { testX(t) })，
// 泡里才调的 nextRunning 这类 helper。只要有一处在泡外用到（调用或当值传），就不算。
// 用处按名字认（跨文件的标识符解析不到声明）：同名的结构体字段、选择子 x.name 不算用处；
// 同名的局部变量 / 参数不算；认不准的一律当泡外，只会多报。别的包（如 _test 外部测试包
// 在另一个目录）看不见，不过它们调不到本包未导出的 helper。
func packageBubbleOnly(files []*ast.File) map[string]bool {
	funcs := map[string]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			// 导出的不算：别的包也能调它，那些用处这里看不见（例：hang.After 只在 hang 自己的测试里泡里用）。
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Body != nil && !fd.Name.IsExported() {
				if _, dup := funcs[fd.Name.Name]; !dup {
					funcs[fd.Name.Name] = fd
				}
			}
		}
	}
	only := map[string]bool{}
	var ranges [][2]token.Pos
	for _, f := range files {
		r, passed := bubbleOf(f)
		ranges = append(ranges, r...)
		for name := range passed {
			only[name] = true
		}
	}
	type use struct {
		pos token.Pos
		in  string // 用到它的顶层函数名；方法、包级声明里为空
	}
	uses := map[string][]use{}
	for _, f := range files {
		sel := map[*ast.Ident]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.SelectorExpr:
				sel[v.Sel] = true
			case *ast.KeyValueExpr:
				if id, ok := v.Key.(*ast.Ident); ok {
					sel[id] = true // 可能是结构体字段名；当成泡外用处也只会多报，这里干脆不算
				}
			}
			return true
		})
		for _, d := range f.Decls {
			in := ""
			var self *ast.Ident
			if fd, ok := d.(*ast.FuncDecl); ok {
				self = fd.Name
				if fd.Recv == nil {
					in = fd.Name.Name
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok || id == self || sel[id] || funcs[id.Name] == nil {
					return true
				}
				if id.Obj != nil && id.Obj.Decl != funcs[id.Name] {
					return true // 同名的局部变量、参数、别的声明
				}
				uses[id.Name] = append(uses[id.Name], use{id.Pos(), in})
				return true
			})
		}
	}
	inRange := func(p token.Pos) bool {
		for _, r := range ranges {
			if p >= r[0] && p <= r[1] {
				return true
			}
		}
		return false
	}
	for changed := true; changed; {
		changed = false
		for name := range funcs {
			if only[name] || len(uses[name]) == 0 {
				continue
			}
			all := true
			for _, u := range uses[name] {
				if !inRange(u.pos) && !(u.in != "" && only[u.in]) {
					all = false
					break
				}
			}
			if all {
				only[name] = true
				changed = true
			}
		}
	}
	return only
}
