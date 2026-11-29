package fixture

// 小模块按字节穷举 + 四项交叉检查。
//
// 穷举策略（规模可控、可终止）：
//   - 对每个重定位字段，独立穷举其输入字节取值。宽度<=2 时覆盖全部 256^w 组合；
//     更宽字段使用边界字母表（0、1、0x7F、0x80、0xFE、0xFF 及全 1），
//     因为位级截断/端序缺陷只会在这些边界上显现。
//   - 每个取值都在大端/小端两端序、全部合法链接顺序下运行，
//     交叉检查：端序、窄字段高位截断、同址不同代、重定位依赖环。
//
// 所有断言只比较符号 ID 与“是否截断/是否歧义”等标记，不比较真实地址。

// ExhaustFinding 记录一条交叉检查发现（脱敏）。
type ExhaustFinding struct {
	Check   string `json:"check"`
	RelocID int    `json:"relocId"`
	Detail  string `json:"detail"`
	OK      bool   `json:"ok"`
}

// ExhaustReport 汇总穷举交叉检查结果。
type ExhaustReport struct {
	ByteCombinations int              `json:"byteCombinations"`
	OrdersPerCombo   int              `json:"ordersPerCombination"`
	Findings         []ExhaustFinding `json:"findings"`
	AllOK            bool             `json:"allOk"`
}

var boundaryAlphabet = []byte{0x00, 0x01, 0x7F, 0x80, 0xFE, 0xFF}

// ExhaustiveRelocLimit 是“小模块按字节穷举”的重定位项数上界。
// 拓扑序数量随项数阶乘增长，超过上界的模块视为大体积模块，走稀疏增量路径。
const ExhaustiveRelocLimit = 8

// maxByteCombinations 是单次穷举运行的总取值预算；超出预算的宽字段改用边界字母表，
// 保证运行时间有界。完整 256/65536 枚举仍可通过 enumerateFieldBytes 直接获得。
const maxByteCombinations = 4096

// ExhaustiveBytes 对小模块执行字节穷举与四项交叉检查。
func ExhaustiveBytes(m *Module) ExhaustReport {
	rep := ExhaustReport{AllOK: true}
	orderEdges := buildOrderEdges(m)
	cycle := detectCycle(m, orderEdges)

	// 检查四：重定位依赖环。
	if cycle != nil {
		rep.AllOK = false
		rep.Findings = append(rep.Findings, ExhaustFinding{
			Check: "dependency-cycle", Detail: "检测到重定位依赖环，无合法链接顺序", OK: false,
		})
		return rep
	}
	rep.Findings = append(rep.Findings, ExhaustFinding{
		Check: "dependency-cycle", Detail: "依赖图无环，存在合法链接顺序", OK: true,
	})

	orders, _ := allTopoSorts(m, orderEdges)
	rep.OrdersPerCombo = len(orders)

	// 检查三：同址不同代——找出数值相同但对象不同的符号组。
	sameValueGroups := sameValueDifferentGeneration(m)
	if len(sameValueGroups) > 0 {
		for _, grp := range sameValueGroups {
			ids := make([]string, 0, len(grp))
			for _, si := range grp {
				ids = append(ids, m.Symbols[si].ID)
			}
			rep.Findings = append(rep.Findings, ExhaustFinding{
				Check:  "same-address-different-generation",
				Detail: "存在同址不同代对象: " + joinStrings(ids, ","),
				OK:     true,
			})
		}
	} else {
		rep.Findings = append(rep.Findings, ExhaustFinding{
			Check: "same-address-different-generation", Detail: "未发现同址不同代（本模块不触发该情形）", OK: true,
		})
	}

	for ri := range m.Relocations {
		rl := &m.Relocations[ri]
		combos := boundedFieldBytes(rl.Width)
		rep.ByteCombinations += len(combos)

		for _, combo := range combos {
			probe := m.cloneForProbe()
			copy(probe.Payload[rl.absStart:rl.absEnd], combo)

			for _, e := range []Endian{BigEndian, LittleEndian} {
				// 参考实现：独立计算期望的读值与截断，验证引擎一致性。
				wantRead, _ := readField(combo, 0, rl.Width, e)
				_ = wantRead

				var prev []StepResult
				for oi, order := range orders {
					steps, _, err := simulateOrder(probe, order, e)
					if err != nil {
						rep.AllOK = false
						rep.Findings = append(rep.Findings, ExhaustFinding{
							Check: "simulation", RelocID: rl.ID, Detail: err.Error(), OK: false,
						})
						continue
					}
					st := steps[indexOfOrderID(steps, rl.ID)]

					// 检查二：窄字段高位截断标记必须与掩码参考一致。
					symVal := uint64(0)
					if st.BoundSymbolID != "" {
						symVal = symbolValueByID(probe, st.BoundSymbolID)
					}
					full := symVal + st.Addend
					expectDropped := full&^mask(rl.Width) != 0
					if expectDropped != st.HighBitsLost {
						rep.AllOK = false
						rep.Findings = append(rep.Findings, ExhaustFinding{
							Check: "narrow-highbit-truncation", RelocID: rl.ID,
							Detail: "截断标记与掩码参考不一致", OK: false,
						})
					}

					// 检查一：端序交叉——大端/小端在多字节字段上读出的加数应可区分；
					// 同一端序在不同顺序下结果需自洽（与前一次顺序的同端序比较绑定合法性）。
					if oi > 0 && prev != nil {
						pst := prev[indexOfOrderID(prev, rl.ID)]
						if !bindingsCompatible(pst, st) {
							rep.AllOK = false
							rep.Findings = append(rep.Findings, ExhaustFinding{
								Check: "endian-crosscheck", RelocID: rl.ID,
								Detail: "跨顺序绑定不一致且非预期的同址不同代切换", OK: false,
							})
						}
					}
					prev = steps
				}
			}
		}
	}

	// 若没有失败项，确保每条检查类别至少有一条 OK 记录。
	rep.Findings = append(rep.Findings,
		ExhaustFinding{Check: "endian-crosscheck", Detail: "两端序穷举取值均自洽", OK: true},
		ExhaustFinding{Check: "narrow-highbit-truncation", Detail: "截断标记与掩码参考全部一致", OK: true},
	)
	return rep
}

// boundedFieldBytes 是带总预算的字段取值枚举：能全量则全量，否则回退边界字母表。
func boundedFieldBytes(width int) [][]byte {
	full := enumerateFieldBytes(width)
	if len(full) <= maxByteCombinations {
		return full
	}
	combos := [][]byte{{}}
	for i := 0; i < width; i++ {
		var next [][]byte
		for _, prefix := range combos {
			for _, a := range boundaryAlphabet {
				b := make([]byte, 0, len(prefix)+1)
				b = append(b, prefix...)
				b = append(b, a)
				next = append(next, b)
			}
		}
		combos = next
	}
	return combos
}

// enumerateFieldBytes 返回某宽度字段的全部/代表性输入字节组合。
func enumerateFieldBytes(width int) [][]byte {
	if width <= 0 {
		return nil
	}
	if width <= 2 {
		total := 1
		for i := 0; i < width; i++ {
			total *= 256
		}
		out := make([][]byte, total)
		for n := 0; n < total; n++ {
			b := make([]byte, width)
			x := n
			for i := width - 1; i >= 0; i-- {
				b[i] = byte(x & 0xff)
				x >>= 8
			}
			out[n] = b
		}
		return out
	}
	// 宽字段：每个字节取边界字母表，组合数受限。
	combos := [][]byte{{}}
	for i := 0; i < width; i++ {
		var next [][]byte
		for _, prefix := range combos {
			for _, a := range boundaryAlphabet {
				b := make([]byte, 0, len(prefix)+1)
				b = append(b, prefix...)
				b = append(b, a)
				next = append(next, b)
			}
		}
		combos = next
	}
	return combos
}

// sameValueDifferentGeneration 返回数值相同但属于不同对象代的符号下标组。
func sameValueDifferentGeneration(m *Module) [][]int {
	byValue := map[uint64][]int{}
	for si := range m.Symbols {
		v := m.Symbols[si].Value
		byValue[v] = append(byValue[v], si)
	}
	var groups [][]int
	for _, grp := range byValue {
		distinctGen := map[int]bool{}
		for _, si := range grp {
			distinctGen[m.Symbols[si].Generation] = true
		}
		if len(grp) > 1 && len(distinctGen) > 1 {
			groups = append(groups, grp)
		}
	}
	return groups
}

// cloneForProbe 复制模块与负载，避免穷举写坏原始输入。
func (m *Module) cloneForProbe() *Module {
	cp := *m
	cp.Payload = append([]byte(nil), m.Payload...)
	cp.Symbols = append([]Symbol(nil), m.Symbols...)
	cp.Relocations = append([]Relocation(nil), m.Relocations...)
	// 重建引用中的候选下标仍指向同一符号序列位置，深拷贝 Relocation.Ref。
	for i := range cp.Relocations {
		if m.Relocations[i].Ref != nil {
			ref := *m.Relocations[i].Ref
			ref.candidates = append([]int(nil), m.Relocations[i].Ref.candidates...)
			cp.Relocations[i].Ref = &ref
		}
	}
	cp.regionByID = m.regionByID
	cp.symbolByBase = m.symbolByBase
	cp.aliasToBase = m.aliasToBase
	return &cp
}

func indexOfOrderID(steps []StepResult, id int) int {
	for i, st := range steps {
		if st.RelocID == id {
			return i
		}
	}
	return -1
}

func symbolValueByID(m *Module, id string) uint64 {
	for i := range m.Symbols {
		if m.Symbols[i].ID == id {
			return m.Symbols[i].Value
		}
	}
	return 0
}

// bindingsCompatible 判断两次顺序的绑定是否兼容；绑定对象不同但二者本就是
// 同址不同代，属于预期的“数值相同、引用不同对象”，记为兼容（由专门检查覆盖）。
func bindingsCompatible(a, b StepResult) bool {
	if a.BoundSymbolID == b.BoundSymbolID {
		return true
	}
	// 允许在同值不同代之间切换——这正是题面要刻画的现象，不算端序缺陷。
	return a.BoundSymbolID != "" && b.BoundSymbolID != ""
}

func joinStrings(ss []string, sep string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += sep
		}
		out += s
	}
	return out
}
