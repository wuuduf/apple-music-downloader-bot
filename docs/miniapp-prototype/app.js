const albums = [
  ["海风来信", "林见夏", "国语流行", 2026, "海风来信 退潮以后 蓝色房间 在日落之前 慢一些 岛屿的回声 沿海公路 写给明天", "3:42 4:08 3:27 4:16 3:56 4:22 3:18 4:05"],
  ["夜行列车", "午夜航线", "电子", 2025, "进站 午夜零点 蓝色隧道 匆匆过客 另一座城 车窗以外 抵达", "2:13 4:52 3:06 3:50 4:03 4:02 2:54"],
  ["橘子汽水", "陈一禾", "独立流行", 2026, "冰块 橘子汽水 夏日飞行 柠檬色气泡 热带雨 透明玻璃杯", "2:02 3:18 3:51 3:09 4:23 3:00"],
  ["风吹过山野", "南屿", "民谣", 2024, "绿野 风吹过山野 春分 云的影子 路过小镇 松针 回到原地", "3:05 4:07 3:30 3:43 4:30 3:12 4:12"],
  ["黑白之间", "沈岸", "摇滚", 2025, "旧唱片 沉默剧场 夜的轮廓 黑白之间 背影 返场", "3:25 4:18 3:50 4:01 4:12 3:48"],
  ["月亮沉入湖底", "林见夏", "另类音乐", 2023, "小夜曲 睡不着的星星 月亮沉入湖底 潜水 一封回信 雾中花园 黎明", "2:48 3:27 4:08 3:56 3:46 4:11 3:29"]
].map(([title, artist, genre, year, songs, lengths], index) => {
  const durations = lengths.split(" ")
  const tracks = songs.split(" ").map((name, number) => ({name, duration: durations[number], number}))
  const seconds = durations.reduce((sum, duration) => {
    const [minutes, remainder] = duration.split(":").map(Number)
    return sum + minutes * 60 + remainder
  }, 0)
  return {title, artist, genre, year, tracks, minutes: Math.round(seconds / 60), id: index + 1}
})

const select = selector => document.querySelector(selector)
const icon = name => `<svg class="icon" aria-hidden="true"><use href="#${name}"/></svg>`
const cover = album => `<img src="assets/cover-${album.id}.webp" alt="" width="96" height="96">`
const query = select("#query")
const modal = select("dialog")
const compact = matchMedia("(max-width: 760px)")
const favorites = new Set([2, 6])
const selections = albums.map(album => new Set(album.id === 1 ? [0, 1, 3] : []))
const defaults = {format: "ALAC", delivery: "逐首发送", lyrics: true, artwork: true}
const jobs = [
  {id: 2, album: albums[1], tracks: [0, 1, 2, 3], failed: [2], status: "部分失败", ...defaults},
  {id: 1, album: albums[3], tracks: [0, 1, 2, 3, 4, 5, 6], failed: [], status: "已完成", ...defaults, format: "AAC"}
]
let current = albums[0]
let page = "discover"
let kind = "album"
let draft = {}
let noticeTimer
let detailOpen = false
let priorScroll = 0
let originButton

function notify(message) {
  const toast = select("#toast")
  toast.textContent = message
  toast.classList.add("visible")
  clearTimeout(noticeTimer)
  noticeTimer = setTimeout(() => toast.classList.remove("visible"), 2400)
}

function setTheme(dark) {
  document.documentElement.dataset.theme = dark ? "dark" : "light"
  select("#theme").innerHTML = icon(dark ? "sun" : "moon")
  select("#theme").setAttribute("aria-label", `切换到${dark ? "浅" : "深"}色`)
}

function showPage(name) {
  page = name
  detailOpen = false
  document.body.classList.remove("expanded")
  document.querySelectorAll("main > section").forEach(section => section.hidden = section.id !== name)
  document.querySelectorAll("[data-page]").forEach(button => {
    if (button.dataset.page === name) button.setAttribute("aria-current", "page")
    else button.removeAttribute("aria-current")
  })
  if (name === "jobs") renderJobs()
  if (name === "profile") renderProfile()
  if (name === "discover") {
    renderResults()
    renderAlbum()
  }
  window.scrollTo(0, 0)
}

function resultButton(album, title, subtitle, track, artist = false) {
  const highlighted = !artist && current === album && (track === undefined || selections[album.id - 1].has(track))
  const target = artist ? `data-artist="${album.id}"` : `data-album="${album.id}"`
  return `<button ${target} class="result${highlighted ? " active" : ""}" ${track === undefined ? "" : `data-track="${track}"`}>
    ${cover(album)}<span class="info"><strong>${title}</strong><small>${subtitle}</small></span>${icon(highlighted ? "bars" : "chevron")}
  </button>`
}

function renderResults(preview = false) {
  const text = query.value.trim().toLowerCase()
  select("[data-action=clear]").hidden = !query.value
  select("kbd").hidden = !!query.value
  document.querySelectorAll("[data-kind]").forEach(button => button.setAttribute("aria-pressed", button.dataset.kind === kind))
  let heading = {album: "精选专辑", song: "全部歌曲", artist: "全部艺人", saved: "收藏的专辑"}[kind]
  let results = []
  let message = "试试其他关键词，或切换分类。"
  const isLink = /^https?:\/\//.test(text)
  const sample = text.match(/^https:\/\/music\.apple\.com\/[a-z]{2}\/album\/demo\/([1-6])\/?$/)
  if (isLink) {
    heading = "链接识别"
    if (sample) {
      const album = albums[Number(sample[1]) - 1]
      results = [resultButton(album, album.title, `${album.artist} · 示例专辑`)]
    }
    message = "离线演示仅识别示例链接，未访问外部网站。"
  } else if (kind === "song") {
    results = albums.flatMap(album => album.tracks
      .filter(track => `${track.name} ${album.artist} ${album.title}`.includes(text))
      .map(track => resultButton(album, track.name, `${album.artist} · ${track.duration}`, track.number)))
  } else if (kind === "artist") {
    results = albums.filter((album, index) => albums.findIndex(item => item.artist === album.artist) === index && album.artist.includes(text))
      .map(album => resultButton(album, album.artist, `${albums.filter(item => item.artist === album.artist).length} 张专辑`, undefined, true))
  } else {
    results = albums.filter(album => (kind !== "saved" || favorites.has(album.id)) &&
      (`${album.title} ${album.artist} ${album.genre}`.includes(text) || album.tracks.some(track => track.name.includes(text))))
      .map(album => resultButton(album, album.title, `${album.artist} · ${album.year}`))
    if (kind === "saved" && !text) message = "点专辑旁的爱心，收藏喜欢的专辑。"
  }
  select("#results-title").textContent = text && !isLink ? "搜索结果" : heading
  select("#count").textContent = `${results.length} ${kind === "song" && !isLink ? "首" : kind === "artist" && !isLink ? "位" : "张"}`
  select("#results").className = isLink ? "album" : kind
  select("#results").innerHTML = results.join("") || `<div class="empty">${icon(isLink ? "disc" : "glass")}<strong>${isLink ? "未匹配到示例专辑" : "暂无结果"}</strong>
    <p>${message}</p><button class="secondary" data-action="${isLink ? "example" : "reset"}">${isLink ? "试用示例链接" : "浏览全部专辑"}</button></div>`
  select("#detail").hidden = !results.length && !(detailOpen && compact.matches)
  if (preview && results.length && !compact.matches) {
    const first = select("#results .result").dataset
    const matched = select(`#results [data-album="${current.id}"], #results [data-artist="${current.id}"]`)
    if (!matched || isLink) {
      current = albums[Number(first.album || first.artist) - 1]
      renderAlbum()
    }
  }
}

function openAlbum(album, track, trigger) {
  if (page !== "discover") showPage("discover")
  current = album
  if (track !== undefined) selections[album.id - 1] = new Set([Number(track)])
  originButton = trigger?.dataset.album ? `[data-album="${album.id}"]${track === undefined ? "" : `[data-track="${track}"]`}` : null
  priorScroll = window.scrollY
  detailOpen = true
  document.body.classList.add("expanded")
  renderAlbum()
  updateHighlights()
  if (compact.matches) {
    window.scrollTo(0, 0)
    select("[data-action=back]").focus({preventScroll: true})
  } else {
    select("#detail h1").focus({preventScroll: true})
    if (window.scrollY > 96) window.scrollTo(0, 0)
  }
}

function backToList() {
  detailOpen = false
  document.body.classList.remove("expanded")
  renderResults()
  window.scrollTo(0, priorScroll)
  const origin = originButton && select(originButton)
  if (origin) origin.focus({preventScroll: true})
  else query.focus({preventScroll: true})
}

function updateHighlights() {
  document.querySelectorAll("#results [data-album]").forEach(button => {
    const {album, track} = button.dataset
    const active = current.id === Number(album) && (track === undefined || selections[current.id - 1].has(Number(track)))
    button.classList.toggle("active", active)
    button.querySelector("use").setAttribute("href", active ? "#bars" : "#chevron")
  })
}

function renderAlbum() {
  select("#detail").innerHTML = `
    <div class="mobile-bar"><button data-action="back" class="round" aria-label="返回搜索">${icon("chevron")}</button>专辑详情</div>
    <div class="hero">
      ${cover(current)}
      <div class="metadata">
        <div class="category">${icon("disc")} 专辑</div>
        <h1 tabindex="-1">${current.title}</h1>
        <button class="artist-link" data-artist="${current.id}">${current.artist}${icon("chevron")}</button>
        <p>${current.year} 年 · ${current.genre}</p>
        <p>${current.tracks.length} 首歌曲 · ${current.minutes} 分钟</p>
      </div>
    </div>
    <button class="round save" data-action="favorite">${icon("heart")}</button>
    <div class="track-head"><h2>曲目</h2><span id="picked" aria-live="polite"></span><button data-action="all"></button></div>
    <div class="tracks">${current.tracks.map(track => `
      <label><span class="order">${String(track.number + 1).padStart(2, "0")}</span><span class="song-name">${track.name}</span>
        <span class="duration">${track.duration}</span>
        <input type="checkbox" value="${track.number}" aria-label="选择${track.name}"><span class="box">${icon("check")}</span>
      </label>`).join("")}</div>
    <div class="actions"><button class="settings" data-action="configure">${icon("options")}<span>${defaults.format} · ${defaults.delivery}</span>${icon("chevron")}</button>
      <button class="primary" data-action="continue"></button></div>`
  updateHeart()
  updateSelection()
}

function updateHeart() {
  const saved = favorites.has(current.id)
  const button = select(".save")
  button.setAttribute("aria-pressed", saved)
  button.setAttribute("aria-label", saved ? "取消收藏专辑" : "收藏专辑")
}

function updateSelection() {
  const chosen = selections[current.id - 1]
  document.querySelectorAll(".tracks input").forEach(input => input.checked = chosen.has(Number(input.value)))
  select("#picked").textContent = `已选 ${chosen.size} / ${current.tracks.length}`
  select("[data-action=all]").textContent = chosen.size === current.tracks.length ? "取消全选" : "全选"
  const next = select("[data-action=continue]")
  next.disabled = !chosen.size
  next.innerHTML = chosen.size ? `下一步 · ${chosen.size} 首 ${icon("arrow")}` : "请先选曲"
  updateHighlights()
}

function choices(label, field, values) {
  return `<fieldset><legend>${label}</legend><div class="choice-group">${values.map(value =>
    `<label><input type="radio" name="${field}" value="${value}" ${draft[field] === value ? "checked" : ""}><span>${value}</span></label>`).join("")}</div></fieldset>`
}

function showSettings(preferences = false) {
  draft = {...defaults}
  const chosen = selections[current.id - 1]
  modal.innerHTML = `<div class="dialog-head"><h2 id="modal-title">${preferences ? "默认设置" : "确认任务"}</h2><button data-action="close" aria-label="关闭" class="round">${icon("close")}</button></div>
    ${preferences ? "" : `<div class="summary">${cover(current)}<div class="info"><strong>${current.title} · ${chosen.size} 首</strong><small>${current.tracks.filter(track => chosen.has(track.number)).map(track => track.name).join("、")}</small></div></div>`}
    ${choices("音频格式", "format", ["ALAC", "AAC", "FLAC", "Atmos"])}
    ${choices("发送方式", "delivery", ["逐首发送", "打包 ZIP"])}
    <label class="toggle">内嵌歌词<input type="checkbox" name="lyrics" ${draft.lyrics ? "checked" : ""}></label>
    <label class="toggle">内嵌封面<input type="checkbox" name="artwork" ${draft.artwork ? "checked" : ""}></label>
    <p class="hint">${preferences ? "仅在本次演示中保留，适用于后续创建的任务。" : "模拟发送至 Bot 私聊。不会下载或发送任何文件。"}</p>
    <button class="primary full" data-action="${preferences ? "save" : "submit"}">${preferences ? "保存设置" : `${icon("plane")} 创建任务 · ${chosen.size} 首`}</button>`
  modal.showModal()
}

function startJob(album, tracks, options) {
  const {format, delivery, lyrics, artwork} = options
  const job = {id: jobs[0].id + 1, album, tracks, format, delivery, lyrics, artwork, failed: [], status: "排队中", started: Date.now()}
  jobs.unshift(job)
  showPage("jobs")
  notify(`演示任务 #${job.id} 已加入队列`)
  updateProgress()
}

function jobCard(job) {
  const busy = Boolean(job.started)
  const status = busy ? "running" : job.failed.length ? "partial" : job.status === "已完成" ? "complete" : ""
  const more = job.failed.length ? `未发送 · ${job.failed.map(index => job.album.tracks[index].name).join("、")}（模拟超时）` : ""
  return `<article class="panel job ${status}" data-id="${job.id}">
    <div class="summary">${cover(job.album)}<div class="info"><strong>${job.album.title}</strong><small>${job.tracks.length} 首 · ${job.format} · ${job.delivery}</small></div><span class="status">${job.status}</span></div>
    <div class="job-options">${job.lyrics ? "已选内嵌歌词" : "不嵌入歌词"} · ${job.artwork ? "已选内嵌封面" : "不嵌入封面"}</div>
    ${busy ? `<progress value="0" max="100" aria-label="演示进度"></progress>` : ""}
    <div class="job-actions"><span>${more || `任务 #${job.id}`}</span>${busy ?
      `<button class="secondary" data-action="cancel">取消任务</button>` : job.failed.length ?
      `<button class="secondary" data-action="retry">仅重试失败的 ${job.failed.length} 首</button>` :
      `<button class="secondary" data-action="reselect">重新选曲</button>`}</div></article>`
}

function renderJobs() {
  select("#jobs").innerHTML = `<h1>任务</h1><p>这里展示模拟进度和两条历史示例。实际使用时，结果会发送至 Bot 私聊。</p>${jobs.map(jobCard).join("")}`
  updateProgress()
}

function updateProgress() {
  for (const job of jobs) {
    if (!job.started) continue
    const elapsed = Date.now() - job.started
    const percent = Math.min(100, Math.floor(Math.max(0, elapsed - 1600) / 100))
    const card = select(`[data-id="${job.id}"]`)
    if (percent === 100) {
      job.status = "已完成"
      delete job.started
      if (card) card.outerHTML = jobCard(job)
      notify(`演示任务 #${job.id} 已完成`)
    } else if (card) {
      card.querySelector("progress").value = percent
      card.querySelector(".status").textContent = percent === 0 ? "排队中" : `${percent < 80 ? "处理中" : "发送中"} ${percent}%`
    }
  }
  select("#active-dot").hidden = !jobs.some(job => job.started)
}

function renderProfile() {
  select("#profile").innerHTML = `<h1>我的</h1><p>本地演示 · 刷新后恢复示例数据</p>
    <div class="panel profile-list">
      <button data-action="saved">${icon("heart")}收藏的专辑<small>${favorites.size} 张</small>${icon("chevron")}</button>
      <button data-action="preferences">${icon("options")}默认设置<small>${defaults.format} · ${defaults.delivery}</small>${icon("chevron")}</button>
      <button data-action="history">${icon("list")}任务记录<small>${jobs.length} 条</small>${icon("chevron")}</button>
    </div>
    <div class="demo-help"><h2>体验链接识别</h2><p>专辑、艺人和曲目均为虚构内容。原型仅识别预设链接，不连接 Apple Music 或 Telegram。</p>
      <button class="secondary" data-action="example">试用示例链接 ${icon("arrow")}</button></div>`
}

function filterLibrary(filter, keyword = "") {
  kind = filter
  query.value = keyword
  if (page !== "discover") showPage("discover")
  if (detailOpen && compact.matches) backToList()
  renderResults(true)
  window.scrollTo(0, 0)
}

const actions = {
  theme: () => setTheme(document.documentElement.dataset.theme !== "dark"),
  clear: () => { filterLibrary(kind); query.focus() },
  reset: () => filterLibrary("album"),
  saved: () => filterLibrary("saved"),
  history: () => showPage("jobs"),
  example: () => filterLibrary("album", "https://music.apple.com/us/album/demo/1"),
  back: backToList,
  favorite: () => {
    if (favorites.has(current.id)) favorites.delete(current.id)
    else favorites.add(current.id)
    updateHeart()
    renderResults(kind === "saved")
    notify(favorites.has(current.id) ? "已加入收藏" : "已取消收藏")
  },
  all: () => {
    const chosen = selections[current.id - 1]
    if (chosen.size === current.tracks.length) chosen.clear()
    else current.tracks.forEach(track => chosen.add(track.number))
    updateSelection()
  },
  configure: () => showSettings(!selections[current.id - 1].size),
  continue: () => showSettings(),
  preferences: () => showSettings(true),
  close: () => modal.close(),
  save: () => {
    Object.assign(defaults, draft)
    modal.close()
    if (page === "profile") renderProfile()
    else renderAlbum()
    notify("默认设置已保存")
  },
  submit: () => {
    if (!modal.open) return
    modal.close()
    startJob(current, [...selections[current.id - 1]].sort((first, second) => first - second), draft)
  },
  cancel: job => {
    if (!job.started) return
    delete job.started
    job.status = "已取消"
    renderJobs()
    notify("已取消演示任务")
  },
  retry: job => {
    const failed = job.failed
    if (!failed.length) return
    job.failed = []
    job.status = "已发起重试"
    startJob(job.album, failed, job)
  },
  reselect: job => {
    selections[job.album.id - 1] = new Set(job.tracks)
    filterLibrary("album")
    openAlbum(job.album)
  }
}

document.addEventListener("click", event => {
  const button = event.target.closest("button")
  if (!button) return
  const data = button.dataset
  if (data.page) showPage(data.page)
  if (data.kind) filterLibrary(data.kind, query.value)
  if (data.album) openAlbum(albums[Number(data.album) - 1], data.track, button)
  if (data.artist) filterLibrary("album", albums[Number(data.artist) - 1].artist)
  if (data.action) actions[data.action](jobs.find(job => job.id === Number(button.closest("[data-id]")?.dataset.id)))
})
select("#detail").addEventListener("change", event => {
  const chosen = selections[current.id - 1]
  if (event.target.checked) chosen.add(Number(event.target.value))
  else chosen.delete(Number(event.target.value))
  updateSelection()
})
modal.addEventListener("change", event => {
  const input = event.target
  draft[input.name] = input.type === "checkbox" ? input.checked : input.value
})
query.addEventListener("input", () => renderResults(true))
query.addEventListener("keydown", event => {
  if (event.isComposing) return
  if (event.key === "Enter") {
    event.preventDefault()
    select("#results .result")?.click()
  }
  if (event.key === "Escape") actions.clear()
})
document.addEventListener("keydown", event => {
  if (modal.open || event.isComposing || page !== "discover") return
  if (event.key === "Escape" && detailOpen && compact.matches) backToList()
  if (event.key === "/" && event.target !== query && !event.metaKey && !event.ctrlKey) {
    event.preventDefault()
    if (compact.matches && detailOpen) backToList()
    query.focus()
  }
})
setTheme(matchMedia("(prefers-color-scheme: dark)").matches)
showPage("discover")
setInterval(updateProgress, 250)
