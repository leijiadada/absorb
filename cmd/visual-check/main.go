// visual-check 端到端可视化回答人工排查 CLI，调用真实 LLM 验证并落盘回答。
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"absorb-agent/internal/conf"
	"absorb-agent/internal/log"
)

func main() {
	// 配置里的相对路径（skills.root、memory.db_path 等）以仓库根为基准，
	// 先切到仓库根再加载，避免从其他目录启动时静默丢技能/记忆。
	cfgPath, err := filepath.Abs(defaultConfigPath)
	ck(err)
	if _, err := chdirRepoRoot(cfgPath); err != nil {
		ck(err)
	}
	cfg := conf.LoadConfig(cfgPath)
	if err := log.InitLogging(cfg.Log); err != nil {
		fatal("init logging: %v", err)
	}

	exitCode := 0
	for _, c := range regressionCases() {
		env, err := newCheckEnv(cfgPath, false)
		ck(err)

		answer, err := env.ask(context.Background(), c.question, "cli-"+c.id)
		ck(err)
		env.closer()

		out, err := os.CreateTemp("", "absorb-visual-"+c.id+"-*.md")
		ck(err)
		_, err = out.WriteString(answer)
		ck(err)
		ck(out.Close())

		ok, asserts := c.evaluate(answer)
		fmt.Printf("[%s] %v -> %s\n回数=%d 输出=%s\n\n", c.id, asserts, pass(ok), len(answer), out.Name())
		if !ok {
			exitCode = 1
		}
	}
	os.Exit(exitCode)
}

func pass(ok bool) string {
	if ok {
		return "PASS"
	}
	return "FAIL"
}

func ck(err error) {
	if err != nil {
		fatal("%v", err)
	}
}

func fatal(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "visual-check: "+f+"\n", a...)
	os.Exit(2)
}
