package rss

import "encoding/xml"

// nyaaSite 仅识别站点来源，暂不做页面类型分类与站点专门适配，条目解析直接走通用 RSS 逻辑。
var nyaaSite = site{
	source: SourceNyaa,
	match:  isNyaa,
}

// isNyaa 判断是否为 Nyaa 源：根节点声明 xmlns:nyaa（抗反代、镜像与空源均有效）。
func isNyaa(attrs []xml.Attr, _ string) bool {
	return hasXMLNS(attrs, "nyaa")
}
