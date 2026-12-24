package share

import (
	"errors"
	"strings"

	"github.com/robfig/cron/v3"
)

func cronParser() cron.Parser {
	return cron.NewParser(cron.SecondOptional | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
}

// NormalizeCron validates and normalizes a cron expression: '?' is treated as
// '*', 5-field (min hour dom month dow) and 6-field (sec min hour dom month
// dow) forms are supported, descriptors like @daily are accepted. A 7-field
// Quartz year column is accepted only when it is '*' or '?'.
func NormalizeCron(expr string) (string, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return "", errors.New("cron 表达式不能为空")
	}
	if strings.HasPrefix(expr, "@") {
		if _, err := cronParser().Parse(expr); err != nil {
			return "", err
		}
		return expr, nil
	}
	expr = strings.ReplaceAll(expr, "?", "*")
	fields := strings.Fields(expr)
	if len(fields) == 7 {
		// Quartz format: sec min hour dom month dow year
		if fields[6] == "*" || fields[6] == "?" {
			fields = fields[:6]
		} else {
			return "", errors.New("cron 暂不支持年份字段（第 7 段只能为 * 或 ?）")
		}
	}
	if len(fields) != 5 && len(fields) != 6 {
		return "", errors.New("cron 表达式需为 5 段（分 时 日 月 周）或 6 段（秒 分 时 日 月 周）")
	}
	norm := strings.Join(fields, " ")
	if _, err := cronParser().Parse(norm); err != nil {
		return "", err
	}
	return norm, nil
}
