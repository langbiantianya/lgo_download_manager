// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package locales

import "io/fs"

// Files 返回内嵌的语言包文件（每种语言一个 <lang>.json），供远程 Web 前端
// 通过 /locales/<lang>.json 读取，避免再维护一份 Web 专用语言包。
func Files() fs.FS { return files }
