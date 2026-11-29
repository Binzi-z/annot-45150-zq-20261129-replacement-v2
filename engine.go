package fixture

// 字节级重定位引擎。
//
// 关键点：
//   - 用标准库之外的“任意宽度 1..8 字节”手写编解码，覆盖大端/小端；
//   - 窄字段写入时按字段宽度做高位截断（不是 64 位全宽写入）；
//   - 一项填补可能覆盖后续记录的输入字节，因此必须在“某个具体链接顺序”上
//     顺序模拟：每次从当前负载字节读加数，再写回截断后的有效值。
//
// 仅使用 Go 标准库；编码细节自行实现以便精确控制截断与端序。

import "fmt"

// Endian 选择字段编解码的字节序。
type Endian int

const (
	BigEndian Endian = iota
	LittleEndian
)

func (e Endian) String() string {
	if e == LittleEndian {
		return "little"
	}
	return "big"
}

// mask 给出低 n 字节全 1 的掩码（n<=8）。
func mask(width int) uint64 {
	if width >= 8 {
		return ^uint64(0)
	}
	return (uint64(1) << (8 * uint(width))) - 1
}

// readField 从负载 buf 的 [start,start+width) 按指定端序读无符号整数。
func readField(buf []byte, start, width int, e Endian) (uint64, error) {
	if start < 0 || start+width > len(buf) || width <= 0 || width > 8 {
		return 0, fmt.Errorf("字段读取越界或宽度非法: start=%d width=%d len=%d", start, width, len(buf))
	}
	var v uint64
	switch e {
	case BigEndian:
		for i := 0; i < width; i++ {
			v = v<<8 | uint64(buf[start+i])
		}
	case LittleEndian:
		for i := width - 1; i >= 0; i-- {
			v = v<<8 | uint64(buf[start+i])
		}
	default:
		return 0, fmt.Errorf("未知端序")
	}
	return v, nil
}

// writeField 把 v 的低 width 字节按指定端序写回 buf（高位截断）。
// 返回被截掉的高位部分，供交叉检查断言“窄字段高位截断”。
func writeField(buf []byte, start, width int, e Endian, v uint64) (dropped uint64, err error) {
	if start < 0 || start+width > len(buf) || width <= 0 || width > 8 {
		return 0, fmt.Errorf("字段写入越界或宽度非法: start=%d width=%d len=%d", start, width, len(buf))
	}
	m := mask(width)
	dropped = v &^ m
	v &= m
	switch e {
	case BigEndian:
		for i := width - 1; i >= 0; i-- {
			buf[start+i] = byte(v & 0xff)
			v >>= 8
		}
	case LittleEndian:
		for i := 0; i < width; i++ {
			buf[start+i] = byte(v & 0xff)
			v >>= 8
		}
	default:
		return 0, fmt.Errorf("未知端序")
	}
	return dropped, nil
}

// StepResult 是单个重定位项在某个具体链接顺序下的执行结果。
// 不含任何真实地址：仅有重定位 ID、绑定到的符号 ID、加数/有效值的“截断标记”等。
type StepResult struct {
	RelocID       int
	BoundSymbolID string // 归一后实际绑定的真实对象代；无法解析时为空
	Addend        uint64 // 读取到的加数（当前负载字节）
	Effective     uint64 // 截断后实际写入的值
	HighBitsLost  bool   // 是否发生窄字段高位截断
	OverlapSource []int  // 本项输入字节被哪些更早的项覆盖（ID 列表）
	CapsGranted   []string
	Verdict       Verdict
	Reasons       []string
}

// Binding 跟踪一次顺序模拟中各对象基名的“当前激活代”，
// 用于在歧义引用中按链接顺序确定唯一真实对象代（最近定位者生效，默认最低代）。
type Binding struct {
	active map[string]int // base -> 当前激活的 symbol 下标
}

func newBinding() *Binding {
	return &Binding{active: map[string]int{}}
}

// bind 记录某个具体代在当前顺序中被显式定位（成为该 base 的激活代）。
func (b *Binding) bind(symbolIdx int, base string) {
	b.active[base] = symbolIdx
}

// resolve 在当前顺序状态下，把一个引用解析成唯一 symbol 下标；无法唯一解析返回 -1。
func (b *Binding) resolve(m *Module, rl *Relocation) int {
	ref := rl.Ref
	if ref.IsZero() {
		return -1
	}
	cand := ref.candidates
	if len(cand) == 0 {
		return -1
	}
	if !ref.ambiguous {
		return cand[0] // 归一后唯一，直接确定
	}
	// 歧义：优先取“同 base 且当前已激活”的候选；多个不同 base 各取激活代，
	// 再退化为最低代，保证确定且可解释。
	bases := map[string]bool{}
	for _, si := range cand {
		bases[m.Symbols[si].Base] = true
	}
	for base := range bases {
		if active, ok := b.active[base]; ok {
			for _, si := range cand {
				if si == active {
					return si
				}
			}
		}
	}
	return cand[0] // 默认：归一候选中的最低代（已按代排序）
}

// overlapSources 找出在给定顺序中、字段区间覆盖当前项输入字节的更早项。
func overlapSources(m *Module, order []int, cur *Relocation) []int {
	var out []int
	for _, id := range order {
		earlier := &m.Relocations[id]
		if earlier.ID == cur.ID {
			break
		}
		// 区间相交即存在字节覆盖。
		if earlier.absStart < cur.absEnd && cur.absStart < earlier.absEnd {
			out = append(out, earlier.ID)
		}
	}
	return out
}

// simulateOrder 在一个具体链接顺序上顺序执行全部重定位，返回逐步结果与最终负载。
// 端序固定由调用方给定；调用方会分别对大端/小端各跑一遍以交叉检查。
func simulateOrder(m *Module, order []int, e Endian) ([]StepResult, []byte, error) {
	buf := make([]byte, len(m.Payload))
	copy(buf, m.Payload)
	bind := newBinding()
	results := make([]StepResult, 0, len(order))

	for _, id := range order {
		rl := &m.Relocations[id]
		addend, err := readField(buf, rl.absStart, rl.Width, e)
		if err != nil {
			return nil, nil, err
		}

		symIdx := bind.resolve(m, rl)
		res := StepResult{
			RelocID:       rl.ID,
			Addend:        addend,
			OverlapSource: overlapSources(m, order[:indexOf(order, id)], rl),
		}

		var effective uint64
		if symIdx >= 0 {
			sym := m.Symbols[symIdx]
			res.BoundSymbolID = sym.ID
			res.CapsGranted = append(res.CapsGranted, sym.Capabilities...)
			bind.bind(symIdx, sym.Base)
			effective = sym.Value + addend
		} else {
			effective = addend // 无引用或无法解析：仅写入加数
		}

		dropped, err := writeField(buf, rl.absStart, rl.Width, e, effective)
		if err != nil {
			return nil, nil, err
		}
		res.Effective = effective & mask(rl.Width)
		res.HighBitsLost = dropped != 0

		// 能力判定（逐用途），具体 Verdict 聚合在 verdict.go。
		res.Verdict, res.Reasons = judgeReloc(m, rl, symIdx)
		results = append(results, res)
	}
	return results, buf, nil
}

func indexOf(s []int, v int) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}
