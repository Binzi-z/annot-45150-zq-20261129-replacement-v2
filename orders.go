package fixture

// 合法链接顺序枚举、依赖环检测与最短错误依赖链。
//
// 两套边要分开：
//   - 顺序约束边（explicit DependsOn）：决定哪些链接顺序“合法”，
//     即其 DAG 的全部拓扑排序；若存在环则没有合法顺序，判为结构否定。
//   - 解释性边（字段字节覆盖 overlap）：不限制合法性，但用于在出错时
//     回溯“一项填补覆盖后续记录输入字节”的最短依赖链。

// buildOrderEdges 仅基于显式 DependsOn 构造顺序约束图（from -> to）。
func buildOrderEdges(m *Module) map[int][]int {
	edges := map[int][]int{}
	idSet := map[int]bool{}
	for _, rl := range m.Relocations {
		idSet[rl.ID] = true
	}
	for _, rl := range m.Relocations {
		for _, dep := range rl.DependsOn {
			if idSet[dep] {
				edges[dep] = append(edges[dep], rl.ID)
			}
		}
	}
	return edges
}

// buildDepEdges 构造用于解释错误的依赖图：显式依赖 + 字段覆盖关系。
func buildDepEdges(m *Module) map[int][]int {
	edges := buildOrderEdges(m)
	for i := range m.Relocations {
		a := &m.Relocations[i]
		for j := range m.Relocations {
			if i == j {
				continue
			}
			b := &m.Relocations[j]
			if a.absStart < b.absEnd && b.absStart < a.absEnd {
				// 区间相交；按 ID 稳定地登记一条覆盖边（较早 ID -> 较晚 ID）。
				from, to := a.ID, b.ID
				if from > to {
					from, to = to, from
				}
				edges[from] = append(edges[from], to)
			}
		}
	}
	// 去重。
	for k := range edges {
		edges[k] = uniqueSortedInts(edges[k])
	}
	return edges
}

// detectCycle 返回任意一个环上的节点序列；无环返回 nil。
func detectCycle(m *Module, edges map[int][]int) []int {
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := map[int]int{}
	var stack []int
	var cycle []int
	var dfs func(int) bool
	dfs = func(u int) bool {
		color[u] = gray
		stack = append(stack, u)
		for _, v := range edges[u] {
			if color[v] == white {
				if dfs(v) {
					return true
				}
			} else if color[v] == gray {
				// 从 v 在栈中的位置到栈顶构成环。
				start := indexOf(stack, v)
				cycle = append([]int(nil), stack[start:]...)
				cycle = append(cycle, v)
				return true
			}
		}
		stack = stack[:len(stack)-1]
		color[u] = black
		return false
	}
	ids := make([]int, 0, len(m.Relocations))
	for _, rl := range m.Relocations {
		ids = append(ids, rl.ID)
	}
	for _, id := range ids {
		if color[id] == white && dfs(id) {
			return cycle
		}
	}
	return nil
}

// maxEnumeratedOrders 是全量拓扑枚举的硬上界。小模块的合法顺序数远小于此；
// 大体积模块（如稀疏映射场景）绝不走全量枚举，而用 topoSortOne 取单个确定顺序。
const maxEnumeratedOrders = 10000

// allTopoSorts 枚举顺序约束 DAG 的全部拓扑排序；超过上界时截断并返回 truncated=true。
func allTopoSorts(m *Module, edges map[int][]int) (orders [][]int, truncated bool) {
	return allTopoSortsBounded(m, edges, maxEnumeratedOrders)
}

// allTopoSortsBounded 枚举拓扑排序，至多保留 cap 个；超出即停止并置 truncated。
func allTopoSortsBounded(m *Module, edges map[int][]int, cap int) ([][]int, bool) {
	ids := make([]int, 0, len(m.Relocations))
	indeg := map[int]int{}
	for _, rl := range m.Relocations {
		ids = append(ids, rl.ID)
		indeg[rl.ID] = 0
	}
	for _, vs := range edges {
		for _, v := range vs {
			indeg[v]++
		}
	}
	var result [][]int
	var cur []int
	visited := map[int]bool{}
	truncated := false

	var recurse func()
	recurse = func() {
		if truncated {
			return
		}
		if len(cur) == len(ids) {
			order := append([]int(nil), cur...)
			result = append(result, order)
			if len(result) >= cap {
				truncated = true
			}
			return
		}
		for _, id := range ids {
			if truncated {
				return
			}
			if visited[id] || indeg[id] != 0 {
				continue
			}
			visited[id] = true
			for _, v := range edges[id] {
				indeg[v]--
			}
			cur = append(cur, id)
			recurse()
			cur = cur[:len(cur)-1]
			for _, v := range edges[id] {
				indeg[v]++
			}
			visited[id] = false
		}
	}
	recurse()
	return result, truncated
}

// topoSortOne 用 Kahn 算法取一个确定性的合法顺序（每步选编号最小的就绪项），
// 供大体积模块在不枚举全部顺序时获得可复现的基线。
func topoSortOne(m *Module, edges map[int][]int) []int {
	indeg := map[int]int{}
	ids := make([]int, 0, len(m.Relocations))
	for _, rl := range m.Relocations {
		ids = append(ids, rl.ID)
		indeg[rl.ID] = 0
	}
	for _, vs := range edges {
		for _, v := range vs {
			indeg[v]++
		}
	}
	var order []int
	for len(order) < len(ids) {
		picked := -1
		for _, id := range ids {
			if indeg[id] == 0 && !containsInt(order, id) {
				picked = id
				break
			}
		}
		if picked == -1 { // 有环：无法形成完整拓扑序
			return nil
		}
		order = append(order, picked)
		for _, v := range edges[picked] {
			indeg[v]--
		}
	}
	return order
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// shortestErrorChain 在解释性依赖图上回溯到一个错误根因，返回节点 ID 最短链。
// 图中入度为 0 的节点视为根（最早的起因）；BFS 保证最短。
func shortestErrorChain(edges map[int][]int, bad int) []int {
	indeg := map[int]int{}
	for u, vs := range edges {
		indeg[u] += 0
		for _, v := range vs {
			indeg[v]++
		}
	}
	prev := map[int]int{bad: -1}
	queue := []int{bad}
	root := bad
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		// 反向邻居：所有满足 u in edges[p] 的 p。
		var preds []int
		for p, vs := range edges {
			for _, v := range vs {
				if v == u {
					preds = append(preds, p)
					break
				}
			}
		}
		if len(preds) == 0 {
			root = u
			break
		}
		for _, p := range preds {
			if _, seen := prev[p]; !seen {
				prev[p] = u
				queue = append(queue, p)
			}
		}
	}
	// 从 root 沿 prev 重建到 bad 的链。
	var chain []int
	cur := root
	for cur != -1 {
		chain = append(chain, cur)
		if cur == bad {
			break
		}
		next, ok := prev[cur]
		if !ok {
			break
		}
		cur = next
	}
	return chain
}

// overlapPairs 列出所有字段区间相交的重定位对（用于报告与穷举交叉检查）。
func overlapPairs(m *Module) [][2]int {
	var out [][2]int
	for i := 0; i < len(m.Relocations); i++ {
		for j := i + 1; j < len(m.Relocations); j++ {
			a, b := &m.Relocations[i], &m.Relocations[j]
			if a.absStart < b.absEnd && b.absStart < a.absEnd {
				out = append(out, [2]int{a.ID, b.ID})
			}
		}
	}
	return out
}

// Validation 是一次完整校验（两端序）的结果。
type Validation struct {
	Reports map[Endian]Report
}

// Validate 对模块在大端、小端下分别枚举全部合法顺序并判定。
// 存在依赖环时直接给出结构否定报告（无合法顺序）。
func Validate(m *Module) *Validation {
	orderEdges := buildOrderEdges(m)
	overlaps := overlapPairs(m)
	cycle := detectCycle(m, orderEdges)

	out := &Validation{Reports: map[Endian]Report{}}
	for _, e := range []Endian{BigEndian, LittleEndian} {
		if cycle != nil {
			out.Reports[e] = Report{
				Module:       m.Name,
				Endian:       e.String(),
				OrderCount:   0,
				Verdict:      Refuted,
				Relocations:  nil,
				Cyclic:       true,
				CycleChain:   cycle,
				OverlapPairs: overlaps,
			}
			continue
		}
		orders, truncated := allTopoSorts(m, orderEdges)
		var stepSets [][]StepResult
		for _, order := range orders {
			steps, _, err := simulateOrder(m, order, e)
			if err != nil {
				panic("内部错误: 已校验字段却模拟失败: " + err.Error())
			}
			stepSets = append(stepSets, steps)
		}
		out.Reports[e] = aggregate(m, e, stepSets, false, nil, overlaps, truncated)
	}
	return out
}
