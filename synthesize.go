package fixture

// 把仓库自带的最小只读样本（fixture.json）合成为一个可校验模块。
//
// 样本本身只描述形状（宽度、两代符号、若干偏移、两个负载区），并不含
// 能力/用途等校验语义。本合成在不改变样本数值的前提下，补足这些语义，
// 并刻意制造题面要求的关键情形：
//   - 两代符号数值相同（同址不同代），仅按数值引用必然歧义；
//   - 窄字段落在宽字段的覆盖范围内，链接顺序改变后续记录读到的输入字节。
//
// 映射约定（仅用于合成，不修改只读样本）：
//   - 样本 offsets 视为扁平负载中的绝对字节位置，据此反查所属负载区，
//     再换算出重定位项所需的“负载区编号 + 相对偏移”；
//   - 每项宽度取 min(widthBytes, 区内剩余字节)，保证字段不越界，
//     于是 offset=1 处得到一个被 offset=0 宽字段覆盖的窄字段。

import "sort"

// SynthesizeModule 由最小样本形状构造一个自洽的演示模块。
func SynthesizeModule(f *FixtureShape) *Module {
	regions := make([]Region, 0, len(f.Regions))
	payloadEnd := 0
	for i, pair := range f.Regions {
		start, end := pair[0], pair[1]
		regions = append(regions, Region{ID: i, Start: start, End: end})
		if end > payloadEnd {
			payloadEnd = end
		}
	}

	// 两代符号同值、不同能力：gen1 仅读，gen2 可读写。
	symbols := make([]Symbol, 0, len(f.SymbolGenerations))
	for _, sg := range f.SymbolGenerations {
		value, gen := sg[0], sg[1]
		caps := []string{"io.read"}
		if gen >= 2 {
			caps = []string{"io.read", "io.write"}
		}
		symbols = append(symbols, Symbol{
			ID:           "OBJ@" + itoa(gen),
			Base:         "OBJ",
			Generation:   gen,
			Value:        uint64(value),
			Address:      int64(value), // 敏感字段，仅内部使用
			Capabilities: caps,
			Aliases:      nil,
		})
	}
	symbols[0].Aliases = []string{"AL"} // 别名挂在第一代上，归一仍指向整个 OBJ

	m := &Module{
		Name:                 "synthesized-from-fixture",
		WidthBytes:           f.WidthBytes,
		DeclaredCapabilities: []string{"io.read", "io.write"},
		Payload:              make([]byte, payloadEnd),
		Symbols:              symbols,
		Regions:              regions,
		Aliases:              map[string]string{"AL": "OBJ"},
	}

	// 三个偏移 -> 三个重定位，覆盖三种引用语法与不同用途。
	usePlan := []struct {
		kind RefKind
		uses []string
	}{
		{RefValue, []string{"io.read"}},  // 仅按数值：同址不同代，歧义
		{RefAlias, []string{"io.write"}}, // 别名归一 + 被前一字段覆盖，且写能力随代变化
		{RefSymbol, []string{"io.read"}}, // 按基名引用，覆盖所有代
	}
	for i, abs := range f.Offsets {
		ri, relOff, width := locateField(regions, abs, f.WidthBytes)
		plan := usePlan[i%len(usePlan)]
		ref := &SymbolRef{Kind: plan.kind}
		switch plan.kind {
		case RefValue:
			ref.Value = uint64(f.SymbolGenerations[0][0])
		case RefAlias:
			ref.Token = "AL"
		case RefSymbol:
			ref.Base = "OBJ"
		}
		m.Relocations = append(m.Relocations, Relocation{
			ID:     i,
			Region: regions[ri].ID,
			Offset: relOff,
			Width:  width,
			Ref:    ref,
			Uses:   plan.uses,
		})
	}

	if err := m.normalize(); err != nil {
		panic("fixture 合成模块自相矛盾: " + err.Error())
	}
	return m
}

// locateField 找到包含绝对偏移 abs 的负载区，返回区下标、区内相对偏移和
// 不越界的字段宽度。
func locateField(regions []Region, abs, width int) (regionIdx, relOff, fieldWidth int) {
	for i, r := range regions {
		if r.Contains(abs) {
			relOff = abs - r.Start
			fieldWidth = width
			if remain := r.End - abs; fieldWidth > remain {
				fieldWidth = remain
			}
			return i, relOff, fieldWidth
		}
	}
	// 理论上不会发生：样本偏移都应落在某区内。
	sort.Slice(regions, func(a, b int) bool { return regions[a].Start < regions[b].Start })
	r := regions[0]
	return 0, abs - r.Start, 1
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
