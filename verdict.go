package fixture

// 能力判定与脱敏报告。
//
// 三值结论（针对每个重定位项与每个被请求用途）：
//   - Supported        ：在所有合法链接顺序下都被授予，且模块已声明该能力；
//   - Refuted          ：存在至少一个合法顺序确定违规（请求了未声明/未授予的能力）；
//   - InsufficientEvidence：无确定违规，但存在顺序使符号无法唯一解析或无法证明被授予。
//
// 报告 DTO 刻意不包含 Symbol.Value / Symbol.Address / 绝对负载地址，
// 仅使用符号 ID、重定位 ID、负载区编号与区内相对偏移。

import "sort"

// Verdict 是三值判定结果。
type Verdict string

const (
	Supported            Verdict = "supported"
	Refuted              Verdict = "refuted"
	InsufficientEvidence Verdict = "insufficient_evidence"
)

// judgeReloc 在一次具体绑定结果（symIdx，-1 表示无法唯一解析）下判定单个重定位项。
func judgeReloc(m *Module, rl *Relocation, symIdx int) (Verdict, []string) {
	reasons := []string{}
	hardViolation := false
	unresolved := false

	if rl.Ref.IsZero() {
		// 纯加数填补不请求任何能力，天然支持。
		return Supported, []string{"纯加数填补，不请求能力"}
	}
	if symIdx < 0 {
		unresolved = true
		reasons = append(reasons, "符号引用无法唯一解析到真实对象代")
	}

	for _, use := range rl.Uses {
		if !hasCapability(m.DeclaredCapabilities, use) {
			hardViolation = true
			reasons = append(reasons, "用途 "+use+" 不在模块已声明能力集中")
			continue
		}
		if symIdx < 0 {
			continue // 已记为无法解析
		}
		if !hasCapability(m.Symbols[symIdx].Capabilities, use) {
			hardViolation = true
			reasons = append(reasons, "绑定对象代 "+m.Symbols[symIdx].ID+" 不授予用途 "+use)
		}
	}

	switch {
	case hardViolation:
		return Refuted, reasons
	case unresolved:
		return InsufficientEvidence, reasons
	default:
		return Supported, reasons
	}
}

// RelocReport 是单个重定位项的对外结论（脱敏）。
type RelocReport struct {
	RelocID        int      `json:"relocId"`
	Region         int      `json:"region"`
	RelativeOffset int      `json:"relativeOffset"` // 区内相对偏移，非真实地址
	Width          int      `json:"width"`
	RequestedUses  []string `json:"requestedUses"`
	AmbiguousRef   bool     `json:"ambiguousRef"`
	Verdict        Verdict  `json:"verdict"`
	BoundSymbolIDs []string `json:"boundSymbolIds,omitempty"` // 各顺序下绑定到的对象代 ID
	Reasons        []string `json:"reasons,omitempty"`
	// 最短错误依赖链（用重定位 ID 表示），无错误时为空。
	ErrorChain []int `json:"errorChain,omitempty"`
}

// Report 是整份模块的对外结论（脱敏）。
type Report struct {
	Module       string        `json:"module"`
	Endian       string        `json:"endian"`
	OrderCount   int           `json:"legalOrderCount"`
	Truncated    bool          `json:"truncated,omitempty"` // 合法顺序数超枚举上界，仅检查了部分顺序
	Verdict      Verdict       `json:"moduleVerdict"`
	Relocations  []RelocReport `json:"relocations"`
	Cyclic       bool          `json:"cyclic,omitempty"`
	CycleChain   []int         `json:"cycleChain,omitempty"`
	OverlapPairs [][2]int      `json:"overlapPairs,omitempty"`
	// 敏感信息自检：保证序列化结果中不出现禁用字段（测试断言）。
}

// aggregate 汇总所有合法顺序的逐步结果，生成脱敏报告。
func aggregate(m *Module, e Endian, orderResults [][]StepResult, cyclic bool, cycle []int, overlaps [][2]int, truncated bool) Report {
	rep := Report{
		Module:       m.Name,
		Endian:       e.String(),
		OrderCount:   len(orderResults),
		Truncated:    truncated,
		OverlapPairs: overlaps,
		Cyclic:       cyclic,
		CycleChain:   cycle,
	}

	// 每个 reloc 跨顺序收集 verdict 与绑定对象。
	type acc struct {
		verdicts map[Verdict]bool
		symbols  map[string]bool
		reasons  map[string]bool
	}
	accs := make([]acc, len(m.Relocations))
	for i := range accs {
		accs[i] = acc{verdicts: map[Verdict]bool{}, symbols: map[string]bool{}, reasons: map[string]bool{}}
	}
	for _, steps := range orderResults {
		for _, st := range steps {
			a := &accs[st.RelocID]
			a.verdicts[st.Verdict] = true
			if st.BoundSymbolID != "" {
				a.symbols[st.BoundSymbolID] = true
			}
			for _, r := range st.Reasons {
				a.reasons[r] = true
			}
		}
	}

	// 依赖图（用于最短错误链）。
	depEdges := buildDepEdges(m)
	rep.Relocations = make([]RelocReport, 0, len(m.Relocations))
	for i := range m.Relocations {
		rl := &m.Relocations[i]
		a := accs[rl.ID]
		v := combineVerdicts(a.verdicts)
		rr := RelocReport{
			RelocID:        rl.ID,
			Region:         rl.Region,
			RelativeOffset: rl.Offset,
			Width:          rl.Width,
			RequestedUses:  append([]string(nil), rl.Uses...),
			AmbiguousRef:   rl.Ref.Ambiguous(),
			Verdict:        v,
		}
		for s := range a.symbols {
			rr.BoundSymbolIDs = append(rr.BoundSymbolIDs, s)
		}
		sort.Strings(rr.BoundSymbolIDs)
		for r := range a.reasons {
			rr.Reasons = append(rr.Reasons, r)
		}
		sort.Strings(rr.Reasons)
		if v != Supported {
			rr.ErrorChain = shortestErrorChain(depEdges, rl.ID)
		}
		rep.Relocations = append(rep.Relocations, rr)
	}

	rep.Verdict = moduleVerdict(rep.Relocations, cyclic, truncated)
	return rep
}

// combineVerdicts 实现跨顺序聚合：任一 refuted 即 refuted；否则任一证据不足即证据不足。
func combineVerdicts(set map[Verdict]bool) Verdict {
	if set[Refuted] {
		return Refuted
	}
	if set[InsufficientEvidence] {
		return InsufficientEvidence
	}
	return Supported
}

func moduleVerdict(rs []RelocReport, cyclic, truncated bool) Verdict {
	if cyclic {
		return Refuted
	}
	hasIE := false
	for _, r := range rs {
		if r.Verdict == Refuted {
			return Refuted
		}
		if r.Verdict == InsufficientEvidence {
			hasIE = true
		}
	}
	// 截断意味着只检查了部分合法顺序：即便当前样本全支持，也不能对外断言支持，
	// 保守降级为证据不足，避免在未枚举顺序上出现假阳性“支持”。
	if hasIE || truncated {
		return InsufficientEvidence
	}
	return Supported
}
