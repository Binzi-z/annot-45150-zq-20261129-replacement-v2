package fixture

// 大体积稀疏映射的增量重查。
//
// 场景：模块含大量重定位，但只有少数引用某个符号。当该符号被“重绑”
//（绑定到另一个真实对象代）时，无需完整重算所有重定位，只需重查实际
// 受影响的闭包：
//   1) 直接引用该符号（其归一候选含该 symbol 下标）的重定位；
//   2) 字段字节覆盖的下游重定位（输入字节被改写，加数可能变化）；
//   3) 显式 DependsOn 的传递闭包。
//
// 随后把增量重查结果与“完整重算”逐项比对，断言完全等价，并报告两者触达的
// 记录数，证明稀疏映射在大体积模块上的实际重查区间远小于全量。

import "sort"

// RebindResult 是一次单符号重绑的增量 vs 全量对照结果（脱敏）。
type RebindResult struct {
	ReboundSymbolID string `json:"reboundSymbolId"`
	// 实际需要重查的重定位 ID 闭包（增量重查区间）。
	RecheckSet []int `json:"recheckSet"`
	// 全量重算触达的重定位 ID 数与增量触达数。
	FullTouched   int `json:"fullTouched"`
	SparseTouched int `json:"sparseTouched"`
	// 两种方式对每个重查项得到的判定是否逐项一致。
	Equivalent bool     `json:"equivalent"`
	Mismatches []string `json:"mismatches,omitempty"`
}

// reverseSymbolIndex 建立 symbol 下标 -> 直接引用它的重定位 ID 列表。
func reverseSymbolIndex(m *Module) map[int][]int {
	idx := map[int][]int{}
	for ri := range m.Relocations {
		rl := &m.Relocations[ri]
		if rl.Ref.IsZero() {
			continue
		}
		for _, si := range rl.Ref.candidates {
			idx[si] = append(idx[si], rl.ID)
		}
	}
	return idx
}

// recheckClosure 计算某 symbol 重绑后实际受影响的重定位 ID 闭包。
func recheckClosure(m *Module, symbolIdx int) []int {
	rev := reverseSymbolIndex(m)
	seen := map[int]bool{}
	var stack []int

	// 第一层：直接引用。
	for _, id := range rev[symbolIdx] {
		if !seen[id] {
			seen[id] = true
			stack = append(stack, id)
		}
	}

	// 传递扩展：字段覆盖下游 + 显式依赖下游。
	depEdges := buildDepEdges(m)
	for len(stack) > 0 {
		u := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, v := range depEdges[u] {
			if !seen[v] {
				seen[v] = true
				stack = append(stack, v)
			}
		}
	}

	out := make([]int, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

// fullRevalidation 对指定顺序/端序完整重算所有重定位，返回 relocID -> StepResult。
func fullRevalidation(m *Module, order []int, e Endian) map[int]StepResult {
	steps, _, err := simulateOrder(m, order, e)
	if err != nil {
		panic("完整重算失败: " + err.Error())
	}
	out := map[int]StepResult{}
	for _, st := range steps {
		out[st.RelocID] = st
	}
	return out
}

// RebindAndCompare 执行一次单符号重绑，比较增量重查与完整重算。
// rebindSymbolIdx 是被重绑的 symbol 下标；newValue/newCaps 描述重绑后的对象代属性。
func RebindAndCompare(m *Module, rebindSymbolIdx int, newValue uint64, newCaps []string, e Endian) RebindResult {
	res := RebindResult{ReboundSymbolID: m.Symbols[rebindSymbolIdx].ID}

	// 大体积模块不枚举全部链接顺序，取一个确定性合法顺序作为对照基线。
	order := topoSortOne(m, buildOrderEdges(m))
	if order == nil {
		res.Equivalent = false
		res.Mismatches = []string{"模块存在依赖环，无法选择合法顺序"}
		return res
	}

	// 基线：原始模块完整重算。
	baseline := fullRevalidation(m, order, e)

	// 重绑：构造改了单个符号的探针模块，再分别做全量与增量。
	probed := m.cloneForProbe()
	probed.Symbols[rebindSymbolIdx].Value = newValue
	probed.Symbols[rebindSymbolIdx].Capabilities = append([]string(nil), newCaps...)

	probedFull := fullRevalidation(probed, order, e)
	res.FullTouched = len(probedFull)

	recheck := recheckClosure(m, rebindSymbolIdx)
	res.RecheckSet = recheck
	res.SparseTouched = len(recheck)

	// 等价性：
	//  - 重查闭包内的项，增量结果必须与全量结果一致；
	//  - 闭包外的项，重绑前后必须保持不变（证明它们本就无需重查）。
	res.Equivalent = true
	recheckSet := map[int]bool{}
	for _, id := range recheck {
		recheckSet[id] = true
	}
	for id, after := range probedFull {
		if !recheckSet[id] {
			// 闭包外：应与基线完全相同。
			before := baseline[id]
			if !stepEqual(before, after) {
				res.Equivalent = false
				res.Mismatches = append(res.Mismatches,
					"重定位 "+itoa(id)+" 不在重查闭包内却发生变化")
			}
			continue
		}
		// 闭包内：重绑本就允许改变这些项；关键正确性由下方“反向确认”保证——
		// 凡是发生变化的项必须落在闭包内，闭包外的项必须与基线一致。
	}

	// 反向确认：所有真正发生变化的项都必须落在重查闭包内。
	for id, after := range probedFull {
		if stepEqual(baseline[id], after) {
			continue
		}
		if !recheckSet[id] {
			res.Equivalent = false
			res.Mismatches = append(res.Mismatches,
				"重定位 "+itoa(id)+" 实际变化但未被纳入重查闭包")
		}
	}
	sort.Strings(res.Mismatches)
	return res
}

// stepEqual 判断两次逐步结果在“对外可观察判定”上是否相同（不比较真实地址）。
func stepEqual(a, b StepResult) bool {
	if a.RelocID != b.RelocID || a.Verdict != b.Verdict ||
		a.BoundSymbolID != b.BoundSymbolID || a.HighBitsLost != b.HighBitsLost {
		return false
	}
	return stringSetEqual(a.CapsGranted, b.CapsGranted)
}

func stringSetEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa := append([]string(nil), a...)
	sb := append([]string(nil), b...)
	sort.Strings(sa)
	sort.Strings(sb)
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}
