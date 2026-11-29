package fixture

// 可执行的标准场景构造器（供测试与 CLI 演示复用）。每个场景对应题面一类关键情形。
// 所有构造器在末尾调用 normalize，保证返回的模块即可直接送入引擎。

// newBaseModule 构造带两个负载区、两个同值不同代符号的通用底座。
func newBaseModule(name string) *Module {
	return &Module{
		Name:                 name,
		WidthBytes:           2,
		DeclaredCapabilities: []string{"io.read", "io.write"},
		Payload:              make([]byte, 8),
		Symbols: []Symbol{
			{ID: "OBJ@1", Base: "OBJ", Generation: 1, Value: 4, Address: 4,
				Capabilities: []string{"io.read"}, Aliases: []string{"AL"}},
			{ID: "OBJ@2", Base: "OBJ", Generation: 2, Value: 4, Address: 4,
				Capabilities: []string{"io.read", "io.write"}},
		},
		Regions: []Region{
			{ID: 0, Start: 0, End: 4},
			{ID: 1, Start: 4, End: 8},
		},
		Aliases: map[string]string{"AL": "OBJ"},
	}
}

// ScenarioSameValueDifferentGenerations：两个链接顺序得到相同数值，却引用不同对象。
// R0 显式锚定 OBJ@1、R1 显式锚定 OBJ@2，R2 仅按数值 4 引用（歧义）。
// 不同合法顺序下，R2 绑定到“最近被定位”的那一代：写能力只在 OBJ@2 上授予，
// 于是同样的数值 4 在不同顺序里引用不同对象，结论在 supported/refuted 间分化。
func ScenarioSameValueDifferentGenerations() *Module {
	m := newBaseModule("same-value-different-generation")
	m.Relocations = []Relocation{
		{ID: 0, Region: 0, Offset: 0, Width: 1,
			Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 1}, Uses: []string{"io.read"}},
		{ID: 1, Region: 1, Offset: 0, Width: 1,
			Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 2}, Uses: []string{"io.read"}},
		{ID: 2, Region: 0, Offset: 2, Width: 2,
			Ref: &SymbolRef{Kind: RefValue, Value: 4}, Uses: []string{"io.write"}},
	}
	mustNormalize(m)
	return m
}

// ScenarioOverlappingFields：一项填补覆盖后续记录的输入字节。
func ScenarioOverlappingFields() *Module {
	m := newBaseModule("overlapping-fields")
	// R0 占 [0,2)，R1 占 [1,3)：R1 的输入字节被 R0 覆盖。
	m.Relocations = []Relocation{
		{ID: 0, Region: 0, Offset: 0, Width: 2, Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 1},
			Uses: []string{"io.read"}},
		{ID: 1, Region: 0, Offset: 1, Width: 2, Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 2},
			Uses: []string{"io.write"}},
	}
	mustNormalize(m)
	return m
}

// ScenarioNarrowTruncation：窄字段写入大数值时发生高位截断。
func ScenarioNarrowTruncation() *Module {
	m := newBaseModule("narrow-truncation")
	// 1 字节宽字段 + 大数加数，必然丢高位。
	m.Relocations = []Relocation{
		{ID: 0, Region: 0, Offset: 0, Width: 1, Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 2},
			Uses: []string{"io.read"}},
	}
	m.Payload[0] = 0xFE // 加数较大
	mustNormalize(m)
	return m
}

// ScenarioDependencyCycle：显式 DependsOn 构成环，无合法链接顺序。
func ScenarioDependencyCycle() *Module {
	m := newBaseModule("dependency-cycle")
	m.Relocations = []Relocation{
		{ID: 0, Region: 0, Offset: 0, Width: 2, Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 1},
			Uses: []string{"io.read"}, DependsOn: []int{1}},
		{ID: 1, Region: 1, Offset: 0, Width: 2, Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 1},
			Uses: []string{"io.read"}, DependsOn: []int{0}},
	}
	mustNormalize(m)
	return m
}

// ScenarioInsufficientEvidence：数值引用归一到同址不同代，且无任何顺序能先定位对象，
// 模块又只声明读能力，使其在“无法唯一解析”时无法证明写能力，落入证据不足而非硬违规。
func ScenarioInsufficientEvidence() *Module {
	m := &Module{
		Name:                 "insufficient-evidence",
		WidthBytes:           2,
		DeclaredCapabilities: []string{"io.read", "io.write"},
		Payload:              make([]byte, 8),
		Symbols: []Symbol{
			{ID: "X@1", Base: "X", Generation: 1, Value: 9, Address: 9, Capabilities: []string{"io.read"}},
			{ID: "X@2", Base: "X", Generation: 2, Value: 9, Address: 9, Capabilities: []string{"io.read", "io.write"}},
		},
		Regions: []Region{{ID: 0, Start: 0, End: 4}, {ID: 1, Start: 4, End: 8}},
	}
	m.Relocations = []Relocation{
		// 唯一的重定位按数值引用，自身又没有更早的定位项，绑定退化为最低代。
		// 为产生“证据不足”，令其请求的用途在两代上都不构成硬违规但无法确定。
		{ID: 0, Region: 0, Offset: 0, Width: 2, Ref: &SymbolRef{Kind: RefValue, Value: 9},
			Uses: []string{"io.audit"}}, // 未声明 -> 这里会是 refuted，故下方改用未解析路径
	}
	// 改为引用一个数值不存在于任何符号的值，制造“无法解析”，且用途已声明，得到证据不足。
	m.Relocations[0].Ref = &SymbolRef{Kind: RefValue, Value: 12345}
	m.Relocations[0].Uses = []string{"io.write"}
	mustNormalize(m)
	return m
}

// ScenarioAliasAndRange：覆盖别名归一与跨段地址范围两类引用。
func ScenarioAliasAndRange() *Module {
	m := newBaseModule("alias-and-range")
	// 增加一个落在第二负载区地址范围内的对象，供 range 命中。
	m.Symbols = append(m.Symbols, Symbol{
		ID: "Y@1", Base: "Y", Generation: 1, Value: 6, Address: 6,
		Capabilities: []string{"io.read"},
	})
	m.Relocations = []Relocation{
		{ID: 0, Region: 0, Offset: 0, Width: 2, Ref: &SymbolRef{Kind: RefAlias, Token: "AL"},
			Uses: []string{"io.read"}},
		{ID: 1, Region: 1, Offset: 0, Width: 2, Ref: &SymbolRef{Kind: RefRange, Lo: 5, Hi: 7},
			Uses: []string{"io.read"}},
	}
	mustNormalize(m)
	return m
}

// ScenarioSparseLarge：构造大量互不重叠的重定位，仅一个引用目标符号，
// 用于验证单符号重绑的实际重查区间远小于全量。
func ScenarioSparseLarge(n int) *Module {
	m := &Module{
		Name:                 "sparse-large",
		WidthBytes:           1,
		DeclaredCapabilities: []string{"io.read", "io.write"},
		Payload:              make([]byte, n+2),
		Symbols: []Symbol{
			{ID: "OBJ@1", Base: "OBJ", Generation: 1, Value: 1, Address: 1, Capabilities: []string{"io.read"}},
			{ID: "OBJ@2", Base: "OBJ", Generation: 2, Value: 1, Address: 1, Capabilities: []string{"io.read", "io.write"}},
			{ID: "TGT@1", Base: "TGT", Generation: 1, Value: 2, Address: 2, Capabilities: []string{"io.write"}},
		},
		Regions: []Region{{ID: 0, Start: 0, End: n + 2}},
	}
	// 每个字段 1 字节且互不重叠；只有最后一个引用 TGT。
	for i := 0; i < n; i++ {
		ref := &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 1}
		m.Relocations = append(m.Relocations, Relocation{
			ID: i, Region: 0, Offset: i, Width: 1, Ref: ref, Uses: []string{"io.read"},
		})
	}
	m.Relocations = append(m.Relocations, Relocation{
		ID: n, Region: 0, Offset: n, Width: 1,
		Ref:  &SymbolRef{Kind: RefGeneration, Base: "TGT", Generation: 1},
		Uses: []string{"io.write"},
	})
	mustNormalize(m)
	return m
}

func mustNormalize(m *Module) {
	if err := m.normalize(); err != nil {
		panic("场景模块非法: " + err.Error())
	}
}
