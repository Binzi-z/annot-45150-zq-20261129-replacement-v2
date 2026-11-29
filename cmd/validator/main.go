// 命令行校验器：仅依赖 Go 标准库。
//
// 用法：
//
//	go run ./cmd/validator                         # 用 fixture.json 合成模块并完整校验
//	go run ./cmd/validator -module module.json     # 校验扩展模块
//	go run ./cmd/validator -scenario overlapping   # 运行具名场景
//
// 输出为脱敏 JSON：只含符号 ID、重定位 ID、负载区编号与区内相对偏移，
// 不含任何解析后的真实地址/数值（由 sanitization 测试强制保证）。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	fixture "example.invalid/localfixture"
)

func main() {
	fixturePath := flag.String("fixture", "fixture.json", "最小只读样本路径")
	modulePath := flag.String("module", "", "扩展模块 JSON（留空则由 fixture 合成）")
	scenario := flag.String("scenario", "", "具名场景: samevalue|overlap|truncation|cycle|insufficient|aliasrange|sparse")
	outPath := flag.String("out", "", "输出文件（留空输出到标准输出）")
	flag.Parse()

	mod, err := selectModule(*fixturePath, *modulePath, *scenario)
	if err != nil {
		fatal(err)
	}

	envelope := map[string]interface{}{
		"validation": fixture.Validate(mod),
	}

	// 字节穷举只对小模块有界可终止；大体积模块改由下方稀疏增量路径覆盖。
	if len(mod.Relocations) <= fixture.ExhaustiveRelocLimit {
		envelope["exhaustive"] = fixture.ExhaustiveBytes(mod)
	} else {
		envelope["exhaustive"] = map[string]interface{}{
			"skipped": true,
			"reason":  "模块重定位数超过小模块穷举上界，改用稀疏增量重查",
			"limit":   fixture.ExhaustiveRelocLimit,
		}
	}

	// 单符号重绑对照：在稀疏大模块上展示“实际重查区间 vs 完整重算”。
	sparse := fixture.ScenarioSparseLarge(64)
	envelope["sparseRebind"] = fixture.RebindAndCompare(sparse, 2, 7, []string{"io.read"}, fixture.BigEndian)

	if err := writeOutput(*outPath, envelope); err != nil {
		fatal(err)
	}
}

// selectModule 根据参数选择待校验模块。
func selectModule(fixturePath, modulePath, scenario string) (*fixture.Module, error) {
	if scenario != "" {
		return namedScenario(scenario), nil
	}
	if modulePath != "" {
		return fixture.LoadModule(modulePath)
	}
	shape, err := fixture.LoadFixtureShape(fixturePath)
	if err != nil {
		return nil, err
	}
	return fixture.SynthesizeModule(shape), nil
}

func namedScenario(name string) *fixture.Module {
	switch name {
	case "samevalue":
		return fixture.ScenarioSameValueDifferentGenerations()
	case "overlap":
		return fixture.ScenarioOverlappingFields()
	case "truncation":
		return fixture.ScenarioNarrowTruncation()
	case "cycle":
		return fixture.ScenarioDependencyCycle()
	case "insufficient":
		return fixture.ScenarioInsufficientEvidence()
	case "aliasrange":
		return fixture.ScenarioAliasAndRange()
	case "sparse":
		return fixture.ScenarioSparseLarge(64)
	default:
		fatal(fmt.Errorf("未知场景 %q", name))
		return nil
	}
}

func writeOutput(path string, v interface{}) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if path == "" {
		_, err = os.Stdout.Write(append(data, '\n'))
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "校验器错误:", err)
	os.Exit(1)
}
