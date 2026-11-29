package fixture

// 自造对象格式的数据模型与加载/归一化。
//
// 设计约束（与 task/PROMPT.txt 对应）：
//   - 每个重定位项含：负载区编号、相对偏移、宽度、符号代引用、允许用途。
//   - 符号别名与跨段地址范围必须先归一到“真实对象代”（base + generation）。
//   - 同址不同代（数值相同、对象不同）是一等公民：仅按数值无法唯一确定对象。
//   - Value/Address 是敏感的“真实地址/数值”，仅允许参与内部计算，
//     任何对外报告（Report 及其子结构）都不得携带它们（见 verdict.go 的脱敏 DTO 与 lint 测试）。

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
)

// RefKind 是符号引用在归一化之前的语法类别。
type RefKind string

const (
	RefNone       RefKind = "none"       // 无引用：纯加数填补
	RefSymbol     RefKind = "symbol"     // 按对象基名引用，覆盖该对象的所有代
	RefGeneration RefKind = "generation" // 精确指定 base + 代
	RefAlias      RefKind = "alias"      // 符号别名，先归一到 base
	RefValue      RefKind = "value"      // 仅按数值引用：可能命中同址不同代
	RefRange      RefKind = "range"      // 跨段地址范围：跨多个负载区/段命中若干对象代
)

// Symbol 是一个“真实对象代”。同一 Base、不同 Generation 的多个 Symbol
// 可以拥有相同的 Value（同址不同代），但代表不同对象、携带不同能力集。
type Symbol struct {
	ID           string   `json:"id"`
	Base         string   `json:"base"`
	Generation   int      `json:"generation"`
	Value        uint64   `json:"value"`             // 敏感：数值，禁止进入报告
	Address      int64    `json:"address,omitempty"` // 敏感：解析后真实地址，禁止进入报告
	Capabilities []string `json:"capabilities"`
	Aliases      []string `json:"aliases,omitempty"`
}

// Region 是一个负载区（段），用半开区间 [Start, End) 描述其在扁平负载中的字节范围。
type Region struct {
	ID    int `json:"id"`
	Start int `json:"start"`
	End   int `json:"end"`
}

func (r Region) Width() int { return r.End - r.Start }

// Contains 判断绝对负载偏移是否落在本区。
func (r Region) Contains(abs int) bool { return abs >= r.Start && abs < r.End }

// SymbolRef 是重定位项里的符号引用（归一化前的语法形式 + 归一化结果）。
type SymbolRef struct {
	Kind       RefKind `json:"kind"`
	Base       string  `json:"base,omitempty"`
	Token      string  `json:"token,omitempty"` // 别名 token 等非地址标识
	Generation int     `json:"generation,omitempty"`
	Value      uint64  `json:"value,omitempty"` // 仅 RefValue 使用
	Lo         int64   `json:"lo,omitempty"`    // 仅 RefRange 使用（输入侧数值，不进报告）
	Hi         int64   `json:"hi,omitempty"`

	// 归一化结果（不序列化）：命中的 Symbol 下标；多于一个即为歧义引用。
	candidates []int
	ambiguous  bool
}

// IsZero 报告引用是否为空（纯加数）。
func (r *SymbolRef) IsZero() bool {
	return r == nil || r.Kind == "" || r.Kind == RefNone
}

// Relocation 是一个重定位项。
type Relocation struct {
	ID        int        `json:"id"`
	Region    int        `json:"region"`
	Offset    int        `json:"offset"` // 相对负载区起点的相对偏移
	Width     int        `json:"width"`  // 字段宽度（字节）
	Ref       *SymbolRef `json:"ref,omitempty"`
	Uses      []string   `json:"uses"` // 本项请求/允许的用途（能力）
	DependsOn []int      `json:"dependsOn,omitempty"`

	// 派生的绝对字节区间（相对整个扁平负载），在 normalize 中填充。
	absStart int
	absEnd   int
}

// Module 是一份待签章校验的虚构模块。
type Module struct {
	Name                 string            `json:"name"`
	WidthBytes           int               `json:"widthBytes"`
	DeclaredCapabilities []string          `json:"declaredCapabilities"`
	Payload              []byte            `json:"payload,omitempty"` // 初始负载；缺省为全 0
	Symbols              []Symbol          `json:"symbols"`
	Regions              []Region          `json:"regions"`
	Relocations          []Relocation      `json:"relocations"`
	Aliases              map[string]string `json:"aliases,omitempty"` // 别名 -> 对象基名

	// 派生索引
	regionByID   map[int]int
	symbolByBase map[string][]int
	aliasToBase  map[string]string
}

// LoadModule 从 JSON 读取扩展模块并完成结构校验与归一化。
func LoadModule(path string) (*Module, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Module
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("解析模块失败: %w", err)
	}
	if err := m.normalize(); err != nil {
		return nil, err
	}
	return &m, nil
}

// normalize 建立索引、把每个引用归一到真实对象代，并做结构校验。
// 注意：引用解析为空不算结构错误（交由判定层给出“否定/证据不足”），
// 但越界、未知负载区、未知基名等结构性问题在此报错。
func (m *Module) normalize() error {
	if m.WidthBytes <= 0 {
		return fmt.Errorf("widthBytes 必须为正数")
	}
	if len(m.Regions) == 0 {
		return fmt.Errorf("模块至少需要一个负载区")
	}

	// 负载区索引与边界。
	m.regionByID = make(map[int]int, len(m.Regions))
	payloadLen := 0
	for i, r := range m.Regions {
		if r.End <= r.Start {
			return fmt.Errorf("负载区 %d 区间非法: [%d,%d)", r.ID, r.Start, r.End)
		}
		if _, dup := m.regionByID[r.ID]; dup {
			return fmt.Errorf("负载区编号 %d 重复", r.ID)
		}
		m.regionByID[r.ID] = i
		if r.End > payloadLen {
			payloadLen = r.End
		}
	}
	if len(m.Payload) == 0 {
		m.Payload = make([]byte, payloadLen)
	} else if len(m.Payload) < payloadLen {
		return fmt.Errorf("负载长度 %d 不足以覆盖最大负载区终点 %d", len(m.Payload), payloadLen)
	}

	// 符号索引：base -> 各代下标；并汇总别名。
	m.symbolByBase = make(map[string][]int)
	m.aliasToBase = make(map[string]string)
	for k, v := range m.Aliases {
		m.aliasToBase[k] = v
	}
	for i := range m.Symbols {
		s := &m.Symbols[i]
		m.symbolByBase[s.Base] = append(m.symbolByBase[s.Base], i)
		for _, a := range s.Aliases {
			m.aliasToBase[a] = s.Base
		}
	}
	for base := range m.symbolByBase {
		idx := m.symbolByBase[base]
		sort.Slice(idx, func(a, b int) bool {
			return m.Symbols[idx[a]].Generation < m.Symbols[idx[b]].Generation
		})
	}

	// 重定位项：计算绝对区间并校验；随后归一引用。
	for i := range m.Relocations {
		rl := &m.Relocations[i]
		if rl.Width <= 0 {
			return fmt.Errorf("重定位 %d 宽度非法", rl.ID)
		}
		ri, ok := m.regionByID[rl.Region]
		if !ok {
			return fmt.Errorf("重定位 %d 引用未知负载区 %d", rl.ID, rl.Region)
		}
		reg := m.Regions[ri]
		rl.absStart = reg.Start + rl.Offset
		rl.absEnd = rl.absStart + rl.Width
		if rl.absStart < reg.Start || rl.absEnd > reg.End {
			return fmt.Errorf("重定位 %d 字段越界: 区[%d,%d) 相对偏移 %d 宽 %d",
				rl.ID, reg.Start, reg.End, rl.Offset, rl.Width)
		}
		if err := m.normalizeRef(rl); err != nil {
			return err
		}
	}
	return nil
}

// normalizeRef 把单个引用归一到候选 Symbol 下标集合。
func (m *Module) normalizeRef(rl *Relocation) error {
	if rl.Ref.IsZero() {
		return nil
	}
	ref := rl.Ref
	var cand []int
	switch ref.Kind {
	case RefSymbol:
		cand = append(cand, m.symbolByBase[ref.Base]...)
		if len(cand) == 0 {
			return fmt.Errorf("重定位 %d 引用未知对象 %q", rl.ID, ref.Base)
		}
	case RefGeneration:
		for _, si := range m.symbolByBase[ref.Base] {
			if m.Symbols[si].Generation == ref.Generation {
				cand = append(cand, si)
			}
		}
		if len(cand) == 0 {
			return fmt.Errorf("重定位 %d 引用未知对象代 %s#%d", rl.ID, ref.Base, ref.Generation)
		}
	case RefAlias:
		base, ok := m.aliasToBase[ref.Token]
		if !ok {
			return fmt.Errorf("重定位 %d 使用未定义别名 %q", rl.ID, ref.Token)
		}
		ref.Base = base
		cand = append(cand, m.symbolByBase[base]...)
	case RefValue:
		// 仅按数值：同址不同代都会命中，天然可能歧义。
		for si := range m.Symbols {
			if m.Symbols[si].Value == ref.Value {
				cand = append(cand, si)
			}
		}
	case RefRange:
		// 跨段地址范围：在所有负载区/段中查找 Address 落入 [Lo,Hi] 的对象代。
		for si := range m.Symbols {
			a := m.Symbols[si].Address
			if a >= ref.Lo && a <= ref.Hi {
				cand = append(cand, si)
			}
		}
	default:
		return fmt.Errorf("重定位 %d 引用类别未知: %q", rl.ID, ref.Kind)
	}
	// 去重并保持稳定顺序。
	ref.candidates = uniqueSortedInts(cand)
	ref.ambiguous = len(ref.candidates) > 1
	return nil
}

// Candidates 暴露归一化后的候选 Symbol 下标（副本）。
func (r *SymbolRef) Candidates() []int {
	if r == nil {
		return nil
	}
	out := make([]int, len(r.candidates))
	copy(out, r.candidates)
	return out
}

// Ambiguous 报告引用是否归一到多个真实对象代。
func (r *SymbolRef) Ambiguous() bool { return r != nil && r.ambiguous }

func uniqueSortedInts(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	sort.Ints(in)
	out := in[:1]
	for _, v := range in[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}

// hasCapability 是能力集合的成员判定。
func hasCapability(set []string, want string) bool {
	for _, c := range set {
		if c == want {
			return true
		}
	}
	return false
}

// FixtureShape 是仓库自带只读样本 fixture.json 的最小形状。
type FixtureShape struct {
	WidthBytes        int     `json:"widthBytes"`
	SymbolGenerations [][]int `json:"symbolGenerations"`
	Offsets           []int   `json:"offsets"`
	Regions           [][]int `json:"regions"`
}

// LoadFixtureShape 读取最小样本形状。
func LoadFixtureShape(path string) (*FixtureShape, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f FixtureShape
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	return &f, nil
}
