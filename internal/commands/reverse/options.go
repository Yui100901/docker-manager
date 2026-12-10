package reverse

import (
	"docker-manager/internal/sensitive"
	"github.com/Yui100901/docker-manager/sdk/runconfig"
	"strings"
)

type ReverseType string

const (
	ReverseCmd     ReverseType = "cmd"
	ReverseCompose ReverseType = "compose"
	ReverseAll     ReverseType = "all"
)

type ReverseOptions struct {
	PreserveVolumes   bool        // 保留匿名卷名称
	FilterDefaultEnvs bool        // 过滤 Docker 默认环境变量
	PrettyFormat      bool        // 格式化输出 docker run 命令
	MergePorts        bool        // 合并连续端口范围
	Save              bool        // 是否保存输出到文件
	ReverseType       ReverseType // 输出类型: cmd | compose | all
	RedactSecrets     bool        // 启用 basic 脱敏，兼容旧开关
	RedactProfile     string      // 脱敏策略: none | basic | strict
}

func (o ReverseOptions) sdkOptions() runconfig.Options {
	profile := o.RedactProfile
	if strings.TrimSpace(profile) == "" {
		if o.RedactSecrets {
			profile = string(sensitive.ProfileBasic)
		} else {
			profile = string(sensitive.DefaultProfile())
		}
	}
	return runconfig.Options{PreserveVolumes: o.PreserveVolumes, MergePorts: o.MergePorts, FilterDefaultEnvs: o.FilterDefaultEnvs, RedactProfile: profile}
}
