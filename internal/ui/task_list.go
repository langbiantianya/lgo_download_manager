// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"strings"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/data/binding"
	"fyne.io/fyne/v2/widget"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/ilocale"
	"lgo_download_manager/internal/rpc"
)

// taskList 是右侧显示下载队列的面板。
type taskList struct {
	svc     rpc.Client
	filter  binding.String
	searchQ binding.String

	// fyne 控件
	list       *widget.List
	panel      *fyne.Container
	headerRow  *fyne.Container
	emptyLabel *widget.Label

	// 表头三列标签引用:applyLanguage 就地 SetText 重译,不重建 widget
	// (重建会丢掉 buildHeader 里的分隔线,也带来无谓的重排)。
	headerName   *widget.Label
	headerSize   *widget.Label
	headerStatus *widget.Label

	// rowMap 将 taskID 映射到活动的 taskRow，以便 O(1) 地派发事件。
	rowMu  sync.Mutex
	rowMap map[string]*taskRow
	// rowTask 是 rowMap 的反向索引。Fyne 复用行控件时可直接找到旧
	// taskID 并删除映射，避免为了修复陈旧 ID 扫描整个 rowMap。
	rowTask map[*taskRow]string

	// cacheMu 保护过滤结果缓存。Length()/UpdateItem()/空状态判断都会
	// 查询过滤结果，没有缓存时每个事件、每一个可见行都要走一次
	// svc.List（阻塞调用，最长 30s 超时）。
	cacheMu    sync.Mutex
	cache      []*api.Task
	cacheKey   string
	cacheValid bool

	// cacheGen 是缓存版本：就地修改（状态事件）或整体失效（集合变化）
	// 时递增。后台取数若在取数期间发现版本变了，说明结果已过期，丢弃
	// 后重新取一轮，避免把旧快照盖到新状态上。
	cacheGen uint64

	// 后台取数的单飞状态：fetching 表示已有一个取数协程在跑，
	// fetchWant 是最近一次请求的过滤键，fetchKey 是正在取数的键。
	// 取值期间过滤条件可能又变了，取完一轮后若 fetchWant 已不同，
	// 直接接着取最新的一轮，避免为中间的每一次变化各起一个协程。
	fetching  bool
	fetchWant string

	// closed 在窗口关闭后置位：后台取数不再切回 Fyne 线程刷新，
	// 避免应用退出后还往已销毁的界面写数据。
	closed bool

	// uiMu 串行化列表控件的整体刷新。生产环境里这些调用都在 Fyne 线程上，
	// 但后台取数完成后经 fyne.Do 派发的刷新仍可能与一次显式 refresh 交叠
	// （测试驱动更是直接在调用方协程上执行 fyne.Do），用它兜底。
	uiMu sync.Mutex
}

func newTaskList(svc rpc.Client, filter binding.String) *taskList {
	tl := &taskList{
		svc:     svc,
		filter:  filter,
		searchQ: binding.NewString(),
		rowMap:  map[string]*taskRow{},
		rowTask: map[*taskRow]string{},
	}
	tl.panel = tl.build()
	return tl
}

func (tl *taskList) container() *fyne.Container { return tl.panel }

// filterKey 返回过滤条件的组合键：状态筛选 + 排序 + 搜索文本。
// 三者任一变化都必须重新向后端取数。
func (tl *taskList) filterKey() string {
	fv, _ := tl.filter.Get()
	sv, _ := tl.searchQ.Get()
	return string(fv) + "\x00" + string(GlobalSettings.TaskSort) + "\x00" + sv
}

// syncListFetch 让 filtered() 就地取数，仅供测试使用。
//
// Fyne 的测试驱动会在调用方协程上直接执行 fyne.Do，后台刷新因此会与
// 测试线程的布局、读取交叠（-race 下必然报错）。测试默认打开它以保证
// 确定性；需要验证异步行为的用例会显式关掉。生产环境始终为 false。
var syncListFetch bool

// filtered 返回当前过滤条件下的任务快照。
//
// 结果被缓存：状态过滤由业务侧（SQL）完成，搜索框匹配 URL 或保存路径，
// 在内存里完成。只有过滤条件本身变化，或集合发生变化（added/deleted、
// 状态筛选下的归属变化）时才会重新调用 svc.List。
//
// 关键约束：这个方法会在 Fyne 的渲染回调（widget.List 的 Length 与
// UpdateItem）里被调用，而 svc.List 是一次阻塞往返（最长 30s）。因此
// 这里只读缓存，绝不在 UI 线程上等 RPC：缓存过期就先用上一次的快照
// 顶着，同时在后台取数，取完再切回 UI 线程刷新列表。
func (tl *taskList) filtered() []*api.Task {
	key := tl.filterKey()
	if syncListFetch {
		return tl.loadSync(key)
	}
	tl.cacheMu.Lock()
	if tl.cacheKey == key {
		tasks, valid := tl.cache, tl.cacheValid
		tl.cacheMu.Unlock()
		if valid {
			return tasks
		}
		// 过滤键没变但缓存过期（例如刚 added/deleted）：先显示旧快照，
		// 避免列表在数据回来之前闪成空白。
		tl.fetchAsync(key)
		return tasks
	}
	tl.cacheMu.Unlock()
	// 过滤键变了：旧快照属于另一个过滤条件，不能拿来冒充新结果。
	tl.fetchAsync(key)
	return nil
}

// loadSync 是测试专用的同步取数路径，语义与后台取数一致。
func (tl *taskList) loadSync(key string) []*api.Task {
	tl.cacheMu.Lock()
	if tl.cacheValid && tl.cacheKey == key {
		tasks := tl.cache
		tl.cacheMu.Unlock()
		return tasks
	}
	tl.cacheMu.Unlock()

	tasks := tl.load(key)

	tl.cacheMu.Lock()
	tl.cache, tl.cacheKey, tl.cacheValid = tasks, key, true
	tl.cacheMu.Unlock()
	return tasks
}

// fetchAsync 在后台按 key 取数。单飞 + 最新键优先：同一时刻最多一个
// 取数协程；取数期间又来了新的键，本轮结束后接着取最新的那一轮。
func (tl *taskList) fetchAsync(key string) {
	tl.cacheMu.Lock()
	tl.fetchWant = key
	if tl.fetching {
		tl.cacheMu.Unlock()
		return
	}
	tl.fetching = true
	tl.cacheMu.Unlock()

	go tl.fetchLoop()
}

// fetchLoop 是后台取数协程：取一轮、写回缓存、在 UI 线程刷新，
// 直到没有更新的请求为止。
func (tl *taskList) fetchLoop() {
	for {
		tl.cacheMu.Lock()
		if tl.closed {
			tl.fetching = false
			tl.cacheMu.Unlock()
			return
		}
		key := tl.fetchWant
		gen := tl.cacheGen
		tl.cacheMu.Unlock()

		tasks := tl.load(key)

		tl.cacheMu.Lock()
		// 取数期间过滤条件变了，或者缓存被状态事件就地改写过：这一轮
		// 的结果已经过期，丢弃并重取，不能把旧状态盖回去。
		stale := tl.cacheGen != gen || tl.fetchWant != key
		closed := tl.closed
		if !stale {
			tl.cache = tasks
			tl.cacheKey = key
			tl.cacheValid = true
		}
		tl.cacheMu.Unlock()

		if !closed && !stale {
			tl.postReload()
		}

		if stale && !closed {
			continue
		}
		if closed {
			tl.cacheMu.Lock()
			tl.fetching = false
			tl.cacheMu.Unlock()
			return
		}
		// 收尾放在刷新之后：fetching 为 false 时，列表已经按新数据重绘过，
		// 测试与调用方可以据此判断「这一轮真的结束了」。
		tl.cacheMu.Lock()
		tl.fetching = false
		tl.cacheMu.Unlock()
		return
	}
}

// load 按过滤键取一次任务列表：状态过滤交给业务侧，搜索在本地完成。
// 取数失败时返回 nil，界面保持「无数据」而不是陈旧结果。
func (tl *taskList) load(key string) []*api.Task {
	filterVal, sortVal, searchVal := splitFilterKey(key)
	tasks, err := tl.svc.List(api.StatusFilter(filterVal), api.TaskSort(sortVal))
	if err != nil {
		return nil
	}
	return filterBySearch(tasks, strings.ToLower(searchVal))
}

// splitFilterKey 把 filterKey 拆回三个组成部分。
func splitFilterKey(key string) (filter, sort, search string) {
	parts := strings.SplitN(key, "\x00", 3)
	for len(parts) < 3 {
		parts = append(parts, "")
	}
	return parts[0], parts[1], parts[2]
}

// postReload 在后台取数完成后切回 Fyne 线程刷新列表。
// 列表还没构造时（单元测试里的部分构造）直接跳过。
func (tl *taskList) postReload() {
	if tl.list == nil {
		return
	}
	tl.cacheMu.Lock()
	closed := tl.closed
	tl.cacheMu.Unlock()
	if closed {
		return
	}
	fyne.Do(func() {
		tl.uiMu.Lock()
		tl.list.Refresh()
		tl.refreshEmptyState()
		tl.uiMu.Unlock()
	})
}

// stop 停止后台取数，窗口关闭时调用。
func (tl *taskList) stop() {
	tl.cacheMu.Lock()
	tl.closed = true
	tl.cacheMu.Unlock()
}

// filterBySearch 返回匹配搜索关键字（URL 或保存路径，大小写不敏感）的任务。
// needle 必须已小写化；空关键字匹配所有任务。
func filterBySearch(tasks []*api.Task, needle string) []*api.Task {
	if needle == "" {
		return tasks
	}
	var out []*api.Task
	for _, t := range tasks {
		if matchesSearch(t, needle) {
			out = append(out, t)
		}
	}
	return out
}

// matchesSearch 报告任务是否匹配已小写的搜索关键字。
func matchesSearch(t *api.Task, needle string) bool {
	return strings.Contains(strings.ToLower(t.URL), needle) ||
		strings.Contains(strings.ToLower(t.SavePath), needle)
}

// invalidate 标记过滤缓存失效：下一次 filtered() 重新向后端取数。
// 递增版本，让正在飞行中的取数结果作废并重取。
func (tl *taskList) invalidate() {
	tl.cacheMu.Lock()
	tl.cacheValid = false
	tl.cacheGen++
	tl.cacheMu.Unlock()
}

// patchProgress 把进度事件就地写进缓存，不递增版本。
//
// 进度事件每个 tick 都会来，而且下一拍就会自愈：为了它作废一次在飞的
// 取数只会让界面反复重取。
func (tl *taskList) patchProgress(t *api.Task) bool {
	return tl.patch(t, false)
}

// patchStatus 应用状态事件并递增缓存版本：状态是权威信息，必须保证
// 正在飞行的取数不会用取数开始前的旧快照把它盖回去。
func (tl *taskList) patchStatus(t *api.Task) bool {
	return tl.patch(t, true)
}

// patch 用事件携带的任务快照就地更新缓存，避免为一次变化重跑整表查询。
// 返回 true 表示缓存的归属/顺序需要后端重新确认（调用方应 invalidate）。
func (tl *taskList) patch(t *api.Task, touchVersion bool) bool {
	sv, _ := tl.searchQ.Get()
	needle := strings.ToLower(sv)
	fv, _ := tl.filter.Get()
	statusFiltered := fv != "" && fv != string(api.FilterAll)

	tl.cacheMu.Lock()
	defer tl.cacheMu.Unlock()
	if touchVersion {
		tl.cacheGen++
	}
	if !tl.cacheValid {
		// 还没有缓存，下一次 filtered() 会整体取数。
		return false
	}
	for i, cur := range tl.cache {
		if cur == nil || cur.ID != t.ID {
			continue
		}
		// 状态筛选下，状态变化可能让任务进出集合，且它在结果中的排序位置
		// 由后端 SQL 决定——UI 不在这里复制那份映射，交给 filtered() 重查。
		if statusFiltered && cur.Status != t.Status {
			return true
		}
		if needle != "" && !matchesSearch(t, needle) {
			// 搜索条件不再匹配：就地移除即可，无需重查。
			tl.cache = append(tl.cache[:i], tl.cache[i+1:]...)
			return false
		}
		tl.cache[i] = t
		return false
	}
	// 不在缓存中：若它应当出现，其在排序中的位置只能由后端给出。
	return !statusFiltered && (needle == "" || matchesSearch(t, needle))
}

// build 组装任务列表面板：表头行加可滚动列表。
func (tl *taskList) build() *fyne.Container {
	tl.list = widget.NewList(
		func() int { return len(tl.filtered()) },
		func() fyne.CanvasObject { return newTaskRow(nil) },
		func(id widget.ListItemID, obj fyne.CanvasObject) {
			tasks := tl.filtered()
			if int(id) >= len(tasks) {
				return
			}
			row := obj.(*taskRow)
			row.bind(tasks[int(id)], tl.svc)
			tl.bindRow(row, tasks[int(id)].ID)
		},
	)
	tl.list.OnSelected = func(id widget.ListItemID) { tl.list.Unselect(id) }

	tl.emptyLabel = widget.NewLabel("")
	tl.emptyLabel.Alignment = fyne.TextAlignCenter
	tl.emptyLabel.Importance = widget.LowImportance
	tl.emptyLabel.SetText(ilocale.T("taskList.empty"))
	tl.headerRow = tl.buildHeader()

	listWithHeader := container.NewBorder(tl.headerRow, nil, nil, nil, tl.list)
	emptyLabel := container.NewCenter(container.NewMax(tl.emptyLabel))
	content := container.NewStack(listWithHeader, emptyLabel)
	tl.refreshEmptyState()
	return content
}

// applyLanguage 在语言切换时刷新 taskList 的可变字符串:表头三列与
// 空状态标签。表头标签持有引用后直接 SetText——不重建 widget,
// 避免额外的布局/重绘,也避免误删 buildHeader 里的分隔线。
//
// taskRow 自身的状态/速度/ETA 等文案在 bind/refresh 时写入;这里把
// rowState 标脏,强制下一轮 refresh 走完整路径覆盖所有翻译字段。
func (tl *taskList) applyLanguage() {
	if tl.emptyLabel != nil {
		tl.emptyLabel.SetText(tl.emptyText())
	}
	if tl.headerName != nil {
		tl.headerName.SetText(ilocale.T("taskList.header.name"))
		tl.headerSize.SetText(ilocale.T("taskList.header.size"))
		tl.headerStatus.SetText(ilocale.T("taskList.header.status"))
	}
	tl.rowMu.Lock()
	for _, row := range tl.rowMap {
		row.st.valid = false
	}
	tl.rowMu.Unlock()
	tl.refresh()
}

// buildHeader 在列表行上方渲染列标题。
func (tl *taskList) buildHeader() *fyne.Container {
	return container.NewVBox(
		tl.buildHeaderRow(),
		widget.NewSeparator(),
	)
}

// buildHeaderRow 渲染表头的标题行(不含底部分隔线),同时把三个标签
// 存进 taskList,供 applyLanguage 就地改名。
func (tl *taskList) buildHeaderRow() fyne.CanvasObject {
	nameLbl := widget.NewLabelWithStyle(ilocale.T("taskList.header.name"), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	sizeLbl := widget.NewLabelWithStyle(ilocale.T("taskList.header.size"), fyne.TextAlignTrailing, fyne.TextStyle{Bold: true})
	statusLbl := widget.NewLabelWithStyle(ilocale.T("taskList.header.status"), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	tl.headerName, tl.headerSize, tl.headerStatus = nameLbl, sizeLbl, statusLbl
	name := container.NewGridWrap(fyne.NewSize(320, 28), nameLbl)
	row := container.NewBorder(nil, nil, nil, container.NewHBox(sizeLbl, statusLbl), name)
	return row
}

// bindRow 在 rowMap 中以 taskID 注册 row。
func (tl *taskList) bindRow(row *taskRow, taskID string) {
	tl.rowMu.Lock()
	if tl.rowMap == nil {
		tl.rowMap = map[string]*taskRow{}
	}
	if tl.rowTask == nil {
		tl.rowTask = map[*taskRow]string{}
	}
	// Fyne 会复用已滚出视口的 row 对象。反向索引让旧 ID 清理保持 O(1)，
	// 防止旧任务的 progress 事件刷新已经绑定到新任务的行。
	if oldID, ok := tl.rowTask[row]; ok && oldID != taskID {
		delete(tl.rowMap, oldID)
	}
	tl.rowMap[taskID] = row
	tl.rowTask[row] = taskID
	tl.rowMu.Unlock()
}

func (tl *taskList) setSearch(s string) {
	_ = tl.searchQ.Set(s)
	tl.refresh()
}

// refresh 在过滤条件或集合变化后重绘列表。数据本身由后台取数协程
// 补齐（filtered 只读缓存），这里不等待 RPC。
func (tl *taskList) refresh() {
	tl.filtered() // 必要时派发后台取数
	tl.uiMu.Lock()
	tl.list.Refresh()
	tl.refreshEmptyState()
	tl.uiMu.Unlock()
}

// refreshEmptyState 只在「当前过滤条件确实已加载完成且结果为空」时
// 显示空状态：取数还没返回就显示空状态，会先闪一下「暂无任务」。
func (tl *taskList) refreshEmptyState() {
	if tl.emptyLabel == nil {
		return
	}
	key := tl.filterKey()
	tl.cacheMu.Lock()
	ready := tl.cacheValid && tl.cacheKey == key
	empty := len(tl.cache) == 0
	tl.cacheMu.Unlock()
	if !ready || !empty {
		tl.emptyLabel.Hide()
		return
	}
	tl.emptyLabel.SetText(tl.emptyText())
	tl.emptyLabel.Show()
}

// emptyText 根据当前是否处于搜索/状态筛选选择空状态措辞：
// 有筛选条件却一个任务都没有，意思不是「还没有任务」。
func (tl *taskList) emptyText() string {
	fv, _ := tl.filter.Get()
	sv, _ := tl.searchQ.Get()
	if strings.TrimSpace(sv) != "" || (fv != "" && fv != string(api.FilterAll)) {
		return ilocale.T("taskList.emptyFiltered")
	}
	return ilocale.T("taskList.empty")
}

// onEvent 把事件反应到列表与对应的行上。
//
// 事件已经携带任务快照，因此非集合类事件只需就地打补丁：progress 事件
// 只更新对应行，状态事件就地替换缓存快照后再刷新可见行，两者都不再触发
// svc.List。只有集合真正变化（added/deleted、状态筛选下的归属变化）才
// 重新向后端取数。
//
// 状态事件到达时，若 row 持有匹配的乐观覆盖，则清掉它，让 refresh 重新按
// 真实 status 渲染（进度事件不清覆盖，以避免乐观闪烁）。
func (tl *taskList) onEvent(ev api.Event) {
	if ev.Task == nil {
		// 集合变化事件（deleted 不带任务快照）：必须重新取数。
		tl.invalidate()
		tl.refresh()
		return
	}

	tl.rowMu.Lock()
	row, ok := tl.rowMap[ev.Task.ID]
	tl.rowMu.Unlock()

	if ev.Why == "progress" {
		// 进度事件只影响该行的进度显示：就地打补丁后直接派发，
		// 不触碰列表本身。
		tl.patchProgress(ev.Task)
		if ok {
			row.onProgress(ev)
		}
		return
	}

	if ok && row.optimisticStatus != nil && *row.optimisticStatus == ev.Task.Status {
		row.optimisticStatus = nil
	}
	if ev.Why == "added" || tl.patchStatus(ev.Task) {
		tl.invalidate()
	}
	tl.refresh()
}

// setOptimistic 给定任务 ID 立刻设置其 row 的乐观状态并刷新。
// 真实事件(status 与乐观值一致)由 onEvent 清掉,这里只负责「立即看见」。
func (tl *taskList) setOptimistic(taskID string, st api.Status) {
	tl.rowMu.Lock()
	row, ok := tl.rowMap[taskID]
	tl.rowMu.Unlock()
	if !ok {
		return
	}
	row.optimisticStatus = &st
	row.Refresh()
}
