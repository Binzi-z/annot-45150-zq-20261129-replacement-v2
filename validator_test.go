package fixture

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- 归一化：别名 / 跨段范围 / 同址不同代 ----

func TestNormalizeAliasRangeAndAmbiguity(t *testing.T) {
	m := ScenarioAliasAndRange()

	// 别名 AL 必须归一到 OBJ 的全部代。
	aliasRef := m.Relocations[0].Ref
	if aliasRef.Kind != RefAlias || aliasRef.Base != "OBJ" {
		t.Fatalf("别名未归一到基名: %+v", aliasRef)
	}
	if len(aliasRef.Candidates()) != 2 || !aliasRef.Ambiguous() {
		t.Fatalf("别名应归一到两代且歧义, 得到 %d 个候选", len(aliasRef.Candidates()))
	}

	// 跨段地址范围 [5,7] 只命中 Address=6 的 Y@1。
	rangeRef := m.Relocations[1].Ref
	if c := rangeRef.Candidates(); len(c) != 1 || m.Symbols[c[0]].ID != "Y@1" {
		t.Fatalf("跨段范围归一错误: %v", c)
	}
}

func TestSameValueDifferentGenerationGroups(t *testing.T) {
	m := ScenarioSameValueDifferentGenerations()
	groups := sameValueDifferentGeneration(m)
	if len(groups) != 1 || len(groups[0]) != 2 {
		t.Fatalf("应识别出一组同址不同代, 得到 %v", groups)
	}
	if m.Symbols[groups[0][0]].Value != m.Symbols[groups[0][1]].Value {
		t.Fatal("同址组数值必须相同")
	}
	if m.Symbols[groups[0][0]].ID == m.Symbols[groups[0][1]].ID {
		t.Fatal("同址组必须是不同对象代")
	}
}

// ---- 字节级：端序 / 窄字段高位截断 ----

func TestEndianAndNarrowTruncation(t *testing.T) {
	buf := make([]byte, 4)

	if dropped, _ := writeField(buf, 0, 2, BigEndian, 0x0102); dropped != 0 {
		t.Fatal("两字节不应截断")
	}
	if got, _ := readField(buf, 0, 2, BigEndian); got != 0x0102 {
		t.Fatalf("大端回读错误: %x", got)
	}
	if got, _ := readField(buf, 0, 2, LittleEndian); got != 0x0201 {
		t.Fatalf("小端回读应得到交换后数值: %x", got)
	}

	// 1 字节窄字段写入超过 255 的值，必须报告被截掉的高位。
	dropped, err := writeField(buf, 0, 1, BigEndian, 0x1FF)
	if err != nil || dropped != 0x100 || buf[0] != 0xFF {
		t.Fatalf("窄字段高位截断错误: dropped=%x buf=%x err=%v", dropped, buf[0], err)
	}
}

// ---- 一项填补覆盖后续记录输入字节 ----

func TestOverwritingChangesLaterAddend(t *testing.T) {
	m := ScenarioOverlappingFields()

	first, _, err := simulateOrder(m, []int{0, 1}, BigEndian)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := simulateOrder(m, []int{1, 0}, BigEndian)
	if err != nil {
		t.Fatal(err)
	}

	r1WhenLate := first[indexOfOrderID(first, 1)]
	r1WhenEarly := second[indexOfOrderID(second, 1)]
	if r1WhenLate.Addend == r1WhenEarly.Addend {
		t.Fatal("被覆盖字段在不同顺序下读到的加数应不同，证明输入字节被前序填补改写")
	}
	if r1WhenEarly.Addend != 0 {
		t.Fatalf("R1 最先执行时加数应为 0, 得到 %d", r1WhenEarly.Addend)
	}
}

// ---- 两个链接顺序得到相同数值，却引用不同对象 ----

func TestSameNumericValueDifferentObjectByOrder(t *testing.T) {
	m := newBaseModule("order-binds-different-object")
	// A 显式锚定到 OBJ@2；B 仅按数值 4 引用（歧义）。
	m.Relocations = []Relocation{
		{ID: 0, Region: 1, Offset: 0, Width: 2,
			Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 2}, Uses: []string{"io.read"}},
		{ID: 1, Region: 0, Offset: 0, Width: 2,
			Ref: &SymbolRef{Kind: RefValue, Value: 4}, Uses: []string{"io.write"}},
	}
	mustNormalize(m)

	anchorFirst, _, err := simulateOrder(m, []int{0, 1}, BigEndian)
	if err != nil {
		t.Fatal(err)
	}
	valueFirst, _, err := simulateOrder(m, []int{1, 0}, BigEndian)
	if err != nil {
		t.Fatal(err)
	}

	bLate := anchorFirst[indexOfOrderID(anchorFirst, 1)]
	bEarly := valueFirst[indexOfOrderID(valueFirst, 1)]

	// 数值相同（同址不同代 Value 都为 4，加数均为 0）……
	if bLate.Effective != bEarly.Effective {
		t.Fatalf("两种顺序写入数值应相同: %d vs %d", bLate.Effective, bEarly.Effective)
	}
	// ……但绑定的对象代与判定不同。
	if bLate.BoundSymbolID == bEarly.BoundSymbolID {
		t.Fatal("不同链接顺序应引用不同对象代")
	}
	if bLate.BoundSymbolID != "OBJ@2" || bEarly.BoundSymbolID != "OBJ@1" {
		t.Fatalf("锚定后应为 OBJ@2，先到默认应为 OBJ@1, 得到 %s / %s",
			bLate.BoundSymbolID, bEarly.BoundSymbolID)
	}
	if bLate.Verdict != Supported || bEarly.Verdict != Refuted {
		t.Fatalf("能力判定应随对象代变化: %s vs %s", bLate.Verdict, bEarly.Verdict)
	}
}

// ---- 链接顺序枚举与依赖环 ----

func TestTopoEnumerationAndCycle(t *testing.T) {
	acyclic := ScenarioOverlappingFields() // 无显式依赖
	edges := buildOrderEdges(acyclic)
	orders, truncated := allTopoSorts(acyclic, edges)
	if truncated || len(orders) != 2 {
		t.Fatalf("两个无依赖项应有 2 个合法顺序且不截断, 得到 %d (truncated=%v)", len(orders), truncated)
	}
	if cyc := detectCycle(acyclic, edges); cyc != nil {
		t.Fatalf("无环图不应报环: %v", cyc)
	}

	cyclic := ScenarioDependencyCycle()
	cyc := detectCycle(cyclic, buildOrderEdges(cyclic))
	if cyc == nil {
		t.Fatal("依赖环必须被检测到")
	}
	v := Validate(cyclic)
	for _, e := range []Endian{BigEndian, LittleEndian} {
		rep := v.Reports[e]
		if !rep.Cyclic || rep.OrderCount != 0 || rep.Verdict != Refuted {
			t.Fatalf("环模块应结构否定且无合法顺序: %+v", rep)
		}
	}
}

// ---- 聚合层：同值歧义项在不同合法顺序引用不同对象代 ----

func TestAggregateAmbiguousItemBindsBothGenerations(t *testing.T) {
	m := ScenarioSameValueDifferentGenerations()
	rep := Validate(m).Reports[BigEndian]

	// 3 个无依赖项 => 3! = 6 个合法顺序。
	if rep.OrderCount != 6 {
		t.Fatalf("应有 6 个合法顺序, 得到 %d", rep.OrderCount)
	}
	var r2 RelocReport
	for _, r := range rep.Relocations {
		if r.RelocID == 2 {
			r2 = r
		}
	}
	if len(r2.BoundSymbolIDs) != 2 {
		t.Fatalf("歧义项 R2 应在不同顺序绑定 OBJ@1 与 OBJ@2, 得到 %v", r2.BoundSymbolIDs)
	}
	if r2.Verdict != Refuted {
		t.Fatalf("存在顺序绑定到只读 OBJ@1 却请求写, 整体应 refuted, 得到 %s", r2.Verdict)
	}
	if rep.Verdict != Refuted {
		t.Fatalf("模块级结论应被 R2 的违规顺序否定, 得到 %s", rep.Verdict)
	}

	// 两种顺序下 R2 写入的有效数值相同（同址 Value=4 + 加数 0），但对象不同。
	a, _, _ := simulateOrder(m, []int{0, 1, 2}, BigEndian) // R2 最后，最近锚定 OBJ@2
	b, _, _ := simulateOrder(m, []int{2, 0, 1}, BigEndian) // R2 最先，默认 OBJ@1
	ra := a[indexOfOrderID(a, 2)]
	rb := b[indexOfOrderID(b, 2)]
	if ra.Effective != rb.Effective || ra.BoundSymbolID == rb.BoundSymbolID {
		t.Fatalf("应数值相同而对象不同: effective=%d/%d bound=%s/%s",
			ra.Effective, rb.Effective, ra.BoundSymbolID, rb.BoundSymbolID)
	}
}

// ---- 三值判定与最短错误依赖链 ----

func TestThreeVerdictsAndShortestChain(t *testing.T) {
	// 支持：显式 gen2（符号下标 1）拥有写能力且模块已声明。
	sup := newBaseModule("supported")
	sup.Relocations = []Relocation{{ID: 0, Region: 0, Offset: 0, Width: 2,
		Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 2}, Uses: []string{"io.write"}}}
	mustNormalize(sup)
	if v, _ := judgeReloc(sup, &sup.Relocations[0], 1); v != Supported {
		t.Fatalf("应为 supported, 得到 %s", v)
	}

	// 证据不足：数值无法解析到任何对象代，但用途已声明（非硬违规）。
	ins := ScenarioInsufficientEvidence()
	rep := Validate(ins).Reports[BigEndian]
	if rep.Relocations[0].Verdict != InsufficientEvidence {
		t.Fatalf("应为证据不足, 得到 %s", rep.Relocations[0].Verdict)
	}
	if len(rep.Relocations[0].ErrorChain) == 0 {
		t.Fatal("证据不足项也应给出错误依赖链")
	}

	// 否定：请求未声明能力。
	ref := newBaseModule("refuted")
	ref.Relocations = []Relocation{{ID: 0, Region: 0, Offset: 0, Width: 2,
		Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 2}, Uses: []string{"io.root"}}}
	mustNormalize(ref)
	if v, _ := judgeReloc(ref, &ref.Relocations[0], 0); v != Refuted {
		t.Fatalf("应为 refuted, 得到 %s", v)
	}

	// 最短错误链：显式依赖 0->1->2，2 出错时链应为 [0 1 2]。
	chainMod := newBaseModule("chain")
	chainMod.Relocations = []Relocation{
		{ID: 0, Region: 0, Offset: 0, Width: 1, Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 1}, Uses: []string{"io.read"}},
		{ID: 1, Region: 0, Offset: 1, Width: 1, Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 1}, Uses: []string{"io.read"}, DependsOn: []int{0}},
		{ID: 2, Region: 0, Offset: 2, Width: 1, Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 1}, Uses: []string{"io.root"}, DependsOn: []int{1}},
	}
	mustNormalize(chainMod)
	chain := shortestErrorChain(buildDepEdges(chainMod), 2)
	want := []int{0, 1, 2}
	if len(chain) != len(want) {
		t.Fatalf("最短链长度错误: %v", chain)
	}
	for i := range want {
		if chain[i] != want[i] {
			t.Fatalf("最短链内容错误: %v", chain)
		}
	}
}

// ---- 脱敏：报告不得包含真实地址/数值字段 ----

func TestReportContainsNoRealAddress(t *testing.T) {
	m := ScenarioAliasAndRange()
	v := Validate(m)
	for _, rep := range v.Reports {
		data, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		s := string(data)
		for _, banned := range []string{`"address"`, `"value"`} {
			if strings.Contains(s, banned) {
				t.Fatalf("报告泄露敏感字段 %s: %s", banned, s)
			}
		}
	}

	// 其它对外 DTO 同样脱敏。
	ex, _ := json.Marshal(ExhaustiveBytes(m))
	rb, _ := json.Marshal(RebindAndCompare(ScenarioSparseLarge(8), 2, 7, []string{"io.read"}, BigEndian))
	for _, data := range [][]byte{ex, rb} {
		s := string(data)
		if strings.Contains(s, `"address"`) || strings.Contains(s, `"value"`) {
			t.Fatalf("对外 DTO 泄露敏感字段: %s", s)
		}
	}
}

// ---- 小模块字节穷举与四项交叉检查 ----

func TestExhaustiveCrossChecks(t *testing.T) {
	small := newBaseModule("exhaustive-small")
	small.Relocations = []Relocation{{ID: 0, Region: 0, Offset: 0, Width: 1,
		Ref: &SymbolRef{Kind: RefGeneration, Base: "OBJ", Generation: 1}, Uses: []string{"io.read"}}}
	mustNormalize(small)

	rep := ExhaustiveBytes(small)
	if !rep.AllOK {
		t.Fatalf("干净模块穷举应全部通过: %+v", rep.Findings)
	}
	if rep.ByteCombinations != 256 {
		t.Fatalf("单字节字段应穷举 256 种, 得到 %d", rep.ByteCombinations)
	}
	if combos := enumerateFieldBytes(2); len(combos) != 65536 {
		t.Fatalf("两字节字段应有 65536 种组合, 得到 %d", len(combos))
	}

	// 环必须被穷举检查判为失败。
	if ExhaustiveBytes(ScenarioDependencyCycle()).AllOK {
		t.Fatal("依赖环场景穷举必须失败")
	}
}

// ---- 大体积稀疏映射：增量重查区间 vs 完整重算 ----

func TestSparseRebindRecheckInterval(t *testing.T) {
	const n = 64
	m := ScenarioSparseLarge(n) // 共 n+1 个重定位，仅最后一个引用 TGT（symbol 下标 2）
	res := RebindAndCompare(m, 2, 7, []string{"io.read"}, BigEndian)

	if !res.Equivalent {
		t.Fatalf("增量重查与完整重算必须等价: %v", res.Mismatches)
	}
	if res.FullTouched != n+1 {
		t.Fatalf("完整重算应触达全部 %d 项, 得到 %d", n+1, res.FullTouched)
	}
	if res.SparseTouched != 1 {
		t.Fatalf("单符号重绑实际重查应仅 1 项, 得到 %d", res.SparseTouched)
	}
	if len(res.RecheckSet) != 1 || res.RecheckSet[0] != n {
		t.Fatalf("重查闭包应只含直接引用项 %d, 得到 %v", n, res.RecheckSet)
	}
}

// ---- 扩展模块文件加载（别名/范围/覆盖/依赖的 JSON 往返）----

func TestLoadModuleFromJSON(t *testing.T) {
	doc := `{
      "name": "external-demo", "widthBytes": 2,
      "declaredCapabilities": ["io.read", "io.write"],
      "symbols": [
        {"id": "K@1", "base": "K", "generation": 1, "value": 10, "address": 10, "capabilities": ["io.read"]},
        {"id": "K@2", "base": "K", "generation": 2, "value": 10, "address": 10, "capabilities": ["io.read", "io.write"]},
        {"id": "Z@1", "base": "Z", "generation": 1, "value": 20, "address": 20, "capabilities": ["io.read"]}
      ],
      "aliases": {"KAL": "K"},
      "regions": [{"id": 0, "start": 0, "end": 4}, {"id": 1, "start": 4, "end": 8}],
      "relocations": [
        {"id": 0, "region": 0, "offset": 0, "width": 2, "ref": {"kind": "alias", "token": "KAL"}, "uses": ["io.read"]},
        {"id": 1, "region": 0, "offset": 1, "width": 2, "ref": {"kind": "range", "lo": 18, "hi": 22}, "uses": ["io.read"]},
        {"id": 2, "region": 1, "offset": 0, "width": 2, "ref": {"kind": "value", "value": 10}, "uses": ["io.write"]}
      ]
    }`
	path := filepath.Join(t.TempDir(), "module.json")
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadModule(path)
	if err != nil {
		t.Fatalf("扩展模块加载失败: %v", err)
	}
	if !m.Relocations[0].Ref.Ambiguous() {
		t.Fatal("别名应归一到 K 的两代并歧义")
	}
	if c := m.Relocations[1].Ref.Candidates(); len(c) != 1 || m.Symbols[c[0]].ID != "Z@1" {
		t.Fatalf("跨段范围应唯一定位 Z@1, 得到 %v", c)
	}
	if pairs := overlapPairs(m); len(pairs) != 1 || pairs[0] != [2]int{0, 1} {
		t.Fatalf("应识别字段覆盖对 [0 1], 得到 %v", pairs)
	}
	if v := Validate(m).Reports[BigEndian].Verdict; v != Refuted {
		t.Fatalf("数值引用写能力在部分顺序违规, 应 refuted, 得到 %s", v)
	}
}

// ---- 端到端：从只读 fixture 合成并校验 ----

func TestSynthesizedFixtureEndToEnd(t *testing.T) {
	shape, err := LoadFixtureShape("fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	m := SynthesizeModule(shape)

	if len(m.Relocations) != 3 || len(m.Symbols) != 2 {
		t.Fatal("合成模块结构数量错误")
	}
	if !m.Relocations[0].Ref.Ambiguous() {
		t.Fatal("按数值引用同址两代必须歧义")
	}
	if pairs := overlapPairs(m); len(pairs) != 1 || pairs[0] != [2]int{0, 1} {
		t.Fatalf("应识别出唯一覆盖对 [0 1], 得到 %v", pairs)
	}

	v := Validate(m)
	for _, e := range []Endian{BigEndian, LittleEndian} {
		rep := v.Reports[e]
		if rep.OrderCount != 6 {
			t.Fatalf("三项无依赖应有 3!=6 个合法顺序, 得到 %d", rep.OrderCount)
		}
		// 别名项在所有顺序都落到只读的第一代，请求写能力必然被否定。
		if rep.Relocations[1].Verdict != Refuted {
			t.Fatalf("别名写请求应被否定: %s", rep.Relocations[1].Verdict)
		}
	}

	// 原始只读样本的输入检查必须继续通过。
	if _, err := os.Stat("fixture.json"); err != nil {
		t.Fatal(err)
	}
}
