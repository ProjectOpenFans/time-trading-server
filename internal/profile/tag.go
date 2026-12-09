package profile

import (
	"regexp"
	"strings"
)

var privateTradingTag = regexp.MustCompile(`(低于|少于|最低(接单|时薪|价|报价)?|起步价|不低于)[¥￥人民币0-9一二三四五六七八九十百千万]|[0-9]+(元|块)(以下|起接)|不(用叫我|接.{0,8}单)|^只接(线上|线下|周末|工作日)|^每周最多(接|卖)|^多接.+的单$`)

func IsTradingPreference(tag string) bool {
	return privateTradingTag.MatchString(strings.Join(strings.Fields(tag), ""))
}
