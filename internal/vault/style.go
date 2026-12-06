package vault

// style.go — оформление. Отдельным файлом, чтобы HTML-шаблоны читались.
// Никаких CDN: vault должен открываться и без интернета (LAN, tailnet).
//
// Раскладка — «оболочка приложения»: шапка сверху, ниже две независимо
// прокручиваемые колонки (дерево и заметка). Так сайдбар не уезжает при
// прокрутке длинного текста, как и в Obsidian.

const vaultCSS = `:root{
  --bg:#0f1115; --card:#161a21; --card2:#1b212a; --text:#e6e9ef; --muted:#8b94a7;
  --line:#252c38; --accent:#7aa2f7; --accent2:#9ece6a; --danger:#f7768e;
  --faint:#5f6879; --sel:rgba(122,162,247,.34);
  --code:#11161d; --radius:12px; --sbw:272px; --on-accent:#fff;
  /* Цвета, которые зависят от светлоты фона: ползунок скроллбара, сила
     подсветки mark и цвета callout'ов. Раньше светлая тема переопределяла
     их отдельными правилами html[data-theme=light] — с восемью темами это
     расползлось бы по селекторам, поэтому теперь это переменные. */
  --sb:rgba(139,148,167,.32); --sbh:rgba(139,148,167,.55); --hlw:38%;
  --co-info:#7aa2f7; --co-tip:#00c2b8; --co-success:#2fd06c; --co-warn:#e0af68;
  --co-danger:#f7768e; --co-example:#bb9af7; --co-quote:#9aa5b8; --co-abstract:#7dcfff;
}
/* Темы — атрибут data-theme на <html>: сервер подставляет тему аккаунта до
   первой отрисовки, поэтому страница не «мигает» из тёмной в светлую.
   deepseek — дефолт и значения в :root выше; amoled — чёрный фон OLED;
   light — прежняя светлая тема (раньше включалась по prefers-color-scheme);
   dracula/nord/gruvbox — известные палитры, kitty/bob — шуточные. */
html[data-theme="amoled"]{
  --bg:#000; --card:#0a0a0a; --card2:#151515; --text:#e8e8e8; --muted:#8d8d8d;
  --line:#1e1e1e; --accent:#8ab4ff; --accent2:#9ece6a; --danger:#ff7a8a;
  --faint:#666; --sel:rgba(138,180,255,.30);
  --code:#000;
}
html[data-theme="light"]{
  --bg:#f7f8fa; --card:#fff; --card2:#f0f2f6; --text:#1d2330; --muted:#69707f;
  --line:#e2e5ec; --accent:#2f6fdb; --accent2:#2f9e44; --danger:#c92a2a; --code:#f1f3f7;
  --faint:#a3a9b5; --sel:rgba(47,111,219,.20);
  --sb:rgba(105,112,127,.35); --sbh:rgba(105,112,127,.55); --hlw:48%;
  --co-info:#3d74e0; --co-tip:#00948b; --co-success:#1fa04b; --co-warn:#b07d28;
  --co-danger:#d4455c; --co-example:#9a6ee0; --co-quote:#69707f; --co-abstract:#3a97c9;
}
/* Dracula: #282a36 / #f8f8f2, фиолетовый и зелёный акценты. */
html[data-theme="dracula"]{
  --bg:#282a36; --card:#21222c; --card2:#343746; --text:#f8f8f2; --muted:#a9b1d6;
  --line:#44475a; --accent:#bd93f9; --accent2:#50fa7b; --danger:#ff5555; --code:#21222c;
  --faint:#6f7799; --sel:rgba(189,147,249,.30);
  --on-accent:#282a36;
  --sb:rgba(189,147,249,.35); --sbh:rgba(189,147,249,.6);
  --co-info:#8be9fd; --co-tip:#8be9fd; --co-success:#50fa7b; --co-warn:#f1fa8c;
  --co-danger:#ff5555; --co-example:#bd93f9; --co-quote:#a9b1d6; --co-abstract:#8be9fd;
}
/* Nord: полярная ночь #2e3440 и «иней» #88c0d0. */
html[data-theme="nord"]{
  --bg:#2e3440; --card:#3b4252; --card2:#434c5e; --text:#eceff4; --muted:#a8b3c7;
  --line:#434c5e; --accent:#88c0d0; --accent2:#a3be8c; --danger:#bf616a; --code:#2b303b;
  --faint:#7f8ba1; --sel:rgba(136,192,208,.30);
  --on-accent:#2e3440;
  --sb:rgba(136,192,208,.35); --sbh:rgba(136,192,208,.6);
  --co-info:#81a1c1; --co-tip:#8fbcbb; --co-success:#a3be8c; --co-warn:#ebcb8b;
  --co-danger:#bf616a; --co-example:#b48ead; --co-quote:#a8b3c7; --co-abstract:#88c0d0;
}
/* Gruvbox dark: тёплый #282828 и горчичный акцент. */
html[data-theme="gruvbox"]{
  --bg:#282828; --card:#32302f; --card2:#3c3836; --text:#ebdbb2; --muted:#a89984;
  --line:#504945; --accent:#fabd2f; --accent2:#b8bb26; --danger:#fb4934; --code:#1d2021;
  --faint:#928374; --sel:rgba(250,189,47,.28);
  --on-accent:#282828;
  --sb:rgba(235,219,178,.3); --sbh:rgba(235,219,178,.55);
  --co-info:#83a598; --co-tip:#8ec07c; --co-success:#b8bb26; --co-warn:#fabd2f;
  --co-danger:#fb4934; --co-example:#d3869b; --co-quote:#a89984; --co-abstract:#83a598;
}
/* Hello Kitty: бело-розовая, акцент #d6336c. */
html[data-theme="kitty"]{
  --bg:#fff4f8; --card:#fff; --card2:#ffe3ee; --text:#4a2436; --muted:#a8758c;
  --line:#ffd3e2; --accent:#d6336c; --accent2:#2f9e44; --danger:#c92a2a; --code:#ffeaf3;
  --faint:#c9a2b2; --sel:rgba(214,51,108,.18);
  --sb:rgba(214,51,108,.35); --sbh:rgba(214,51,108,.6); --hlw:48%;
  --co-info:#3d74e0; --co-tip:#0a8f84; --co-success:#1fa04b; --co-warn:#a8721f;
  --co-danger:#c9254d; --co-example:#a34fd0; --co-quote:#a8758c; --co-abstract:#2f8fc4;
}
/* SpongeBob: губка жёлтая (#ffd93b) на глубоководном синем. */
html[data-theme="bob"]{
  --bg:#0b2e4a; --card:#103c5e; --card2:#15496f; --text:#f4f1de; --muted:#9fc4dc;
  --line:#1d5478; --accent:#ffd93b; --accent2:#7ae582; --danger:#ff6b8a; --code:#08243a;
  --faint:#6f96b2; --sel:rgba(255,217,59,.28);
  --on-accent:#0b2e4a;
  --sb:rgba(255,217,59,.3); --sbh:rgba(255,217,59,.55);
  --co-info:#7ec8f2; --co-tip:#5fe0d0; --co-success:#7ae582; --co-warn:#ffd93b;
  --co-danger:#ff6b8a; --co-example:#c39bf5; --co-quote:#9fc4dc; --co-abstract:#8fd3ff;
}
/* Немного характера шуточным темам: имя в шапке — цветом акцента. */
html[data-theme="kitty"] header .brand,html[data-theme="bob"] header .brand{color:var(--accent)}
/* color-scheme: тёмная тема у нас дефолтная — без этого браузер рисует
   нативные контролы (чекбоксы задач, поля, скроллбары) светлыми. Светлые
   темы перечислены одним правилом: light-схема объявляется ровно один раз,
   иначе новую светлую тему легко забыть. */
html{-webkit-text-size-adjust:100%;color-scheme:dark}
html[data-theme="light"],html[data-theme="kitty"]{color-scheme:light}
*{box-sizing:border-box}
/* Авторский display у .btn/.fmtbar перебивает браузерное [hidden]{display:none}
   (специфичность выше), из-за чего «исходник» был виден в чтении. Явное
   правило возвращает hidden его смысл для всех элементов. */
[hidden]{display:none !important}
/* Прозрачный тонкий скроллбар: ползунок полупрозрачный, дорожка невидима.
   Цвет ползунка — из переменной темы, чтобы на светлом фоне он был темнее. */
*{scrollbar-width:thin;scrollbar-color:var(--sb) transparent}
::-webkit-scrollbar{width:11px;height:11px}
::-webkit-scrollbar-track,::-webkit-scrollbar-corner{background:transparent}
::-webkit-scrollbar-thumb{background:var(--sb);border-radius:8px;
  border:3px solid transparent;background-clip:content-box}
::-webkit-scrollbar-thumb:hover{background:var(--sbh);border:3px solid transparent;background-clip:content-box}
body{margin:0;background:var(--bg);color:var(--text);
  font:16px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,sans-serif;
  display:flex;flex-direction:column;height:100vh;height:100dvh;overflow:hidden}
/* Выделение текста в цвет темы: браузерное синее выбивалось из палитры,
   особенно в amoled и gruvbox. --sel объявлена в каждой теме. */
::selection{background:var(--sel);color:var(--text)}
textarea,select{caret-color:var(--accent)}
/* Поля ввода по умолчанию берут системный шрифт браузера, а не тот, что у
   страницы — отсюда «другой шрифт» в поиске. Наследуем явно. */
button,input,textarea,select{font-family:inherit}
a{color:var(--accent);text-decoration:none}
a:hover{text-decoration:underline}
header{flex:0 0 auto;display:flex;align-items:center;gap:8px;
  padding:calc(8px + env(safe-area-inset-top)) 14px 8px;background:var(--bg);
  border-bottom:1px solid var(--line)}
/* Бренд не сжимается, пока вкладкам есть где жить: max-width 40% — порог,
   после которого длинное название уже режется многоточием. Вкладки забирают
   остаток ширины и прокручиваются. */
header .brand{flex:0 1 auto;max-width:40%;font-weight:650;font-size:15px;letter-spacing:.2px;
  color:var(--text);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
header .sp{flex:1}
header a.btn,header button.btn{white-space:nowrap}
/* Меню темы: кнопка в шапке и выпадающий список. Позиционируем от обёртки,
   чтобы меню не растягивало header и не уезжало на узком экране. */
.theme-wrap{position:relative;display:inline-flex}
.theme-menu{position:absolute;right:0;top:calc(100% + 6px);z-index:30;min-width:170px;
  margin:0;padding:4px;display:flex;flex-direction:column;gap:2px;
  max-height:min(62vh,330px);overflow:auto;overscroll-behavior:contain;
  background:var(--card);border:1px solid var(--line);border-radius:10px;
  box-shadow:0 10px 28px rgba(0,0,0,.35)}
.theme-menu[hidden]{display:none}
.theme-menu button{-webkit-appearance:none;appearance:none;display:flex;align-items:center;gap:8px;
  text-align:left;padding:7px 10px;border:0;border-radius:7px;background:none;
  color:var(--text);font:inherit;font-size:14px;cursor:pointer}
.theme-menu button:hover{background:var(--card2)}
.theme-menu button[aria-checked="true"]{background:var(--card2);font-weight:600}
.theme-menu button[aria-checked="true"]::after{content:"✓";margin-left:auto;color:var(--accent)}
/* Кружок фона темы: среди восьми подписей так проще целиться. Цвет приходит
   из data-theme-color в шаблоне (themeDefs в theme.go). */
.theme-dot{flex:0 0 auto;width:11px;height:11px;border-radius:50%;
  border:1px solid var(--line);box-shadow:0 0 0 1px color-mix(in srgb,var(--bg) 60%,transparent)}
.wrap{flex:1 1 auto;display:flex;min-height:0}

/* ---------- сайдбар с деревом ---------- */
.sidebar{flex:0 0 var(--sbw);width:var(--sbw);display:flex;flex-direction:column;
  overflow:hidden;overscroll-behavior:contain;position:relative;
  border-right:1px solid var(--line);padding:12px 8px 0;background:var(--bg)}
/* Тянущаяся граница сайдбара. Ширина хранится в cookie, чтобы не писать на
   сервер и переживать перезагрузку у гостя тоже. */
.sb-resizer{position:absolute;top:0;right:0;bottom:0;width:8px;z-index:5;
  cursor:col-resize;touch-action:none}
.sb-resizer:hover,.sb-resizer:focus-visible{background:color-mix(in srgb,var(--accent) 35%,transparent);
  outline:none}
@media (max-width:820px){.sb-resizer{display:none}}
.sb-head{flex:0 0 auto}
.sidebar>ul.tree{flex:1 1 auto;min-height:0;overflow:auto;overscroll-behavior:contain;padding-bottom:8px}
/* «новая заметка» и корзина — внизу сайдбара, всегда на виду */
.sb-foot{flex:0 0 auto;display:flex;align-items:center;gap:8px;margin-top:8px;
  padding:8px 0 calc(8px + env(safe-area-inset-bottom));border-top:1px solid var(--line)}
.sb-foot .sb-new{flex:1 1 auto;justify-content:center}
.sb-foot .sb-trash{flex:0 0 auto;padding:7px 10px;font-size:16px;line-height:1.2}
.sb-search{padding:0 4px 10px}
.sb-search input{width:100%;padding:6px 10px;font-size:14px;border-radius:8px;
  border:1px solid var(--line);background:var(--card);color:var(--text)}
.sb-empty{padding:12px 8px;color:var(--muted);font-size:13px}
ul.tree{list-style:none;margin:0;padding:0}
ul.tree ul.tree{padding-left:14px;margin:0}
li.folder>ul.tree{display:none}
li.folder.open>ul.tree{display:block}
.row{display:flex;align-items:center;gap:6px;width:100%;padding:4px 6px;border:0;border-radius:6px;
  background:none;color:var(--text);font:inherit;font-size:14px;line-height:1.35;text-align:left;
  cursor:pointer;white-space:nowrap;overflow:hidden}
.row:hover{background:var(--card);text-decoration:none}
.row.active{background:color-mix(in srgb,var(--accent) 24%,transparent);font-weight:600}
.row .nm{overflow:hidden;text-overflow:ellipsis}
.row .tw{flex:0 0 12px;width:12px;height:12px;display:inline-flex;align-items:center;justify-content:center;
  color:var(--muted);font-size:11px;line-height:1}
li.folder>.row .tw::before{content:"›";display:inline-block;font-size:15px;line-height:1;transform:rotate(0deg);transition:transform .13s ease}
li.folder.open>.row .tw::before{content:"›";transform:rotate(90deg)}
li.folder>.row{font-weight:600}
.row .cnt{margin-left:auto;font-size:11px;color:var(--muted);flex:0 0 auto;padding-left:6px}
/* ☰ видна на всех ширинах: на телефоне открывает шторку, на десктопе
   скрывает/показывает колонку сайдбара. */
.btn.nav-toggle{display:inline-flex}
.scrim{display:none}
/* Скрытие дерева на десктопе кнопкой ☰. */
body.sb-hidden .sidebar{display:none}

/* ---------- содержимое ---------- */
main{flex:1 1 auto;min-width:0;overflow:auto;overscroll-behavior:contain;padding:22px 24px 72px}
main.plain{overflow:auto;padding:0 16px 48px}
main.plain>*{max-width:none}
.btn{display:inline-flex;align-items:center;gap:6px;padding:7px 11px;border-radius:9px;
  border:1px solid var(--line);background:var(--card);color:var(--text);font-size:14px;cursor:pointer;
  -webkit-appearance:none;appearance:none;line-height:1.2}
.btn:hover{border-color:var(--accent);text-decoration:none}
.btn.primary{background:var(--accent);border-color:var(--accent);color:var(--on-accent)}
.btn.danger{color:var(--danger)}
.btn[disabled]{opacity:.5;pointer-events:none}
.muted{color:var(--muted)}
.small{font-size:13px}
h1{font-size:1.6rem;line-height:1.25;margin:.2em 0 .5em}
h2{font-size:1.28rem;margin:1.6em 0 .5em}
h3{font-size:1.1rem;margin:1.4em 0 .4em}
h4,h5,h6{font-size:1rem;margin:1.2em 0 .3em}
p{margin:.7em 0}
.markdown img{max-width:100%;height:auto;border-radius:8px;display:block;margin:1em auto}
.markdown ul,.markdown ol{padding-left:1.4em}
.markdown li{margin:.25em 0}
.markdown li>input[type=checkbox]{margin:0 .45em 0 0;vertical-align:middle;
  width:15px;height:15px;cursor:pointer;accent-color:var(--accent);flex:0 0 auto}
/* Задача — это пункт списка, но маркер «•» рядом с галочкой лишний, как и в
   Obsidian. :has понимают Safari 15.4+ и все актуальные браузеры. */
.markdown li:has(>input[type=checkbox]){list-style:none;margin-left:-1.15em}
.markdown blockquote{margin:1em 0;padding:.2em 1em;border-left:3px solid var(--accent);color:var(--muted);background:var(--card)}
/* Callouts Obsidian: > [!info] … Цвет типа — в --co, иконка уже в HTML. */
.markdown .callout{margin:1em 0;padding:10px 14px;border-radius:10px;border:1px solid var(--line);
  border-left:3px solid var(--co,var(--accent));background:var(--card);color:var(--text)}
.markdown .callout .callout-title{display:flex;align-items:center;gap:8px;font-weight:600;
  margin:2px 0 2px;color:var(--co,var(--accent))}
.markdown .callout .callout-title svg{width:16px;height:16px;flex:0 0 auto}
.markdown .callout p{margin:.45em 0}
.markdown .callout :last-child{margin-bottom:.2em}
.callout-info{--co:var(--co-info)}.callout-note{--co:var(--co-info)}.callout-todo{--co:var(--co-info)}
.callout-tip{--co:var(--co-tip)}.callout-success{--co:var(--co-success)}.callout-question{--co:var(--co-warn)}
.callout-warning{--co:var(--co-warn)}.callout-danger{--co:var(--co-danger)}.callout-bug{--co:var(--co-danger)}
.callout-example{--co:var(--co-example)}.callout-quote{--co:var(--co-quote)}.callout-abstract{--co:var(--co-abstract)}
/* Хайлайты ==текст==: цвет подложки — --hl, его ставит рендер, когда текст
   начинается с цветного кружка-эмодзи; без него — жёлтый по умолчанию.
   Текст хайлайта остаётся обычным: подкрашивается только фон. Насыщенность
   подложки — --hlw: на светлом фоне те же 38% выцветают. Цвета callout'ов
   выше тоже переменные: светлые темы объявляют свои значения рядом с --bg,
   а не отдельными правилами на каждый селектор. */
.markdown mark{background:color-mix(in srgb,var(--hl,#f2c94c) var(--hlw),transparent);color:inherit;padding:0 .15em;border-radius:4px}
/* Светлые темы объявляют --hlw и --co-*: отдельные правила на каждый
   селектор больше не нужны. */
/* Формулы KaTeX: сервер отдаёт <span class="math">tex</span>, KaTeX рисует
   внутрь. display-вариант — блочный, с горизонтальной прокруткой. */
.markdown .math-display{margin:.9em 0;overflow-x:auto;overflow-y:hidden;text-align:center;padding:2px 0}
.markdown span.math{white-space:nowrap}
.markdown code{background:var(--code);border:1px solid var(--line);border-radius:6px;padding:.1em .35em;font-size:.9em;
  font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
.markdown pre{background:var(--code);border:1px solid var(--line);border-radius:10px;padding:12px 14px;overflow:auto;position:relative}
.markdown pre code{background:none;border:0;padding:0;font-size:.86em;line-height:1.5}
/* Кнопка «копировать» у блочного кода: полупрозрачная, чтобы не спорить с
   кодом за внимание, на hover — заметнее. */
.codecopy{position:absolute;top:6px;right:6px;padding:2px 8px;font-size:12px;line-height:1.3;
  border-radius:7px;border:1px solid var(--line);background:var(--card);color:var(--muted);
  opacity:.55;cursor:pointer;font-family:inherit}
.codecopy:hover{opacity:1;color:var(--text);border-color:var(--accent)}
.markdown table{border-collapse:collapse;width:100%;display:block;overflow-x:auto;margin:1em 0;font-size:.95em}
.markdown th,.markdown td{border:1px solid var(--line);padding:6px 10px;text-align:left}
.markdown th{background:var(--card2)}
.markdown hr{border:0;border-top:1px solid var(--line);margin:1.6em 0}
.markdown a.wl{border-bottom:1px dashed var(--accent)}
.markdown a.wl.missing{color:var(--danger);border-bottom-color:var(--danger);text-decoration:line-through}
.markdown .footnotes{font-size:.9em;color:var(--muted)}
.notice{margin-bottom:16px;padding:10px 12px;border:1px solid var(--line);border-radius:10px;background:var(--card);font-size:14px}
.notice.err{border-color:var(--danger);color:var(--danger)}
.card{background:var(--card);border:1px solid var(--line);border-radius:var(--radius);padding:14px 16px;margin-bottom:12px}
.card h3{margin:0 0 4px;font-size:1rem;font-weight:600}
.card a{color:var(--text)}
.card:hover{border-color:var(--accent)}
.card .meta{display:flex;gap:10px;flex-wrap:wrap;color:var(--muted);font-size:12.5px;margin-top:6px}
.group{margin-top:22px}
.group h2{font-size:.82rem;text-transform:uppercase;letter-spacing:.09em;color:var(--muted);
  border:0;margin:0 0 8px;padding:0}
.note-row{display:block;margin-bottom:8px;padding:9px 12px;border:1px solid var(--line);border-radius:10px;
  background:var(--card);color:var(--text)}
.note-row:hover{border-color:var(--accent);text-decoration:none}
.note-row .t{font-weight:600}
.note-row .meta{display:block;color:var(--muted);font-size:12.5px;margin-top:2px}
.note-meta{color:var(--muted);font-size:13px;margin-bottom:18px;display:flex;gap:12px;flex-wrap:wrap;align-items:center}
.toolbar{display:flex;gap:8px;flex-wrap:wrap;margin-bottom:16px;align-items:center}
textarea{width:100%;min-height:62vh;padding:14px;border-radius:12px;border:1px solid var(--line);
  background:var(--card);color:var(--text);font:15px/1.55 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;
  tab-size:2;resize:vertical}
input[type=text],input[type=password],input[type=search]{width:100%;padding:10px 12px;border-radius:10px;
  border:1px solid var(--line);background:var(--card);color:var(--text);font-size:16px}
input:focus,textarea:focus{outline:2px solid color-mix(in srgb,var(--accent) 55%,transparent);outline-offset:1px}
label{display:block;font-size:13px;color:var(--muted);margin:0 0 6px}
.field{margin:0 0 14px}
.hit{background:var(--card);border:1px solid var(--line);border-radius:10px;padding:10px 12px;margin-bottom:8px}
.hit .t{font-weight:600}
.hit .line{color:var(--muted);font-size:13px;margin-top:4px;word-break:break-word}
.mark{background:color-mix(in srgb,var(--accent) 28%,transparent);border-radius:3px}
/* Карточка входа: фиксированная ширина по кнопкам, по центру, оформление как
   у остального UI (--card, --line, --radius). Инпуты width:100% растягиваются
   ровно до ширины ряда кнопок — поля и кнопки совпадают по краям. */
.login{width:min(22rem,92vw);margin:12vh auto 0;padding:22px 22px 18px;
  background:var(--card);border:1px solid var(--line);border-radius:var(--radius)}
.login h1{font-size:1.25rem;margin-bottom:4px;text-align:center}
.login form{margin-top:18px}
/* Кнопки в ряд по ширине карточки: flex:1 растягивает обе до краёв,
   nowrap не даёт «войти как гость» переломиться. */
.login-btns{display:flex;gap:8px;margin-top:16px;flex-wrap:wrap}
.login-btns .btn{flex:1 1 auto;white-space:nowrap}
.btn.guest{background:var(--card2)}
.badge{font-size:11px;padding:2px 8px;border-radius:999px;border:1px solid var(--line);
  background:var(--card2);color:var(--muted);white-space:nowrap}
.toc{border:1px solid var(--line);border-radius:10px;padding:10px 14px;margin-bottom:20px;background:var(--card);font-size:14px}
.toc b{display:block;margin-bottom:4px;color:var(--muted);font-size:12px;text-transform:uppercase;letter-spacing:.08em}
.blank{color:var(--muted);padding:24px 0;text-align:center}
#preview{display:none}

/* ---------- просмотр вложений поверх страницы ---------- */
.modal{position:fixed;inset:0;z-index:60;display:flex;align-items:center;justify-content:center;
  padding:16px;background:rgba(0,0,0,.74)}
.modal[hidden]{display:none}
.modal-box{display:flex;flex-direction:column;max-width:min(1080px,96vw);max-height:92vh;
  background:var(--bg);border:1px solid var(--line);border-radius:12px;overflow:hidden;
  box-shadow:0 24px 60px rgba(0,0,0,.55)}
.modal-bar{display:flex;align-items:center;gap:8px;padding:8px 10px;border-bottom:1px solid var(--line)}
.modal-title{flex:1 1 auto;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;
  font-size:13px;color:var(--muted)}
.modal-body{overflow:auto;padding:12px;display:flex;min-height:120px;background:var(--card)}
/* Модалка открыта — страница под ней не скроллится: main и сайдбар заморожены,
   сама модалка скроллит своё .modal-body. */
body.modal-open main,body.modal-open .sidebar{overflow:hidden}
.modal-body>*{margin:auto}
.modal-body img,.modal-body video{max-width:100%;max-height:74vh;height:auto;border-radius:8px}
.modal-body audio{width:min(560px,80vw)}
.modal-body iframe.pdf{width:min(900px,86vw);height:74vh;border:0;border-radius:8px;background:#fff}

/* лёгкий просмотр PDF: pdf.js рисует страницы по мере приближения к экрану,
   поэтому на медленном канале первая страница видна, пока остальные ещё едут. */
.pdfview{display:flex;flex-direction:column;width:min(900px,86vw);height:74vh;max-height:78vh;
  background:var(--card2);border:1px solid var(--line);border-radius:8px;overflow:hidden}
/* «на весь экран»: на iOS Element.requestFullscreen нет, поэтому основной путь —
   этот класс; на десктопе он же дублируется настоящим fullscreen. */
.pdfview.max{position:fixed;inset:6px;width:auto;height:auto;max-height:none;z-index:70;
  box-shadow:0 24px 60px rgba(0,0,0,.6)}
.pdfbar{flex:0 0 auto;display:flex;align-items:center;gap:6px;padding:6px 8px;
  border-bottom:1px solid var(--line);background:var(--card)}
.pdfbar .btn.pg{padding:3px 9px;font-size:15px;line-height:1.15;min-width:30px;justify-content:center}
.pdfnum{width:52px;padding:4px 6px;text-align:center;font-size:13px;border-radius:7px;
  border:1px solid var(--line);background:var(--bg);color:var(--text);font-variant-numeric:tabular-nums}
.pdftotal{font-size:12px;color:var(--muted);font-variant-numeric:tabular-nums;white-space:nowrap}
.pdfbar .sp{flex:1 1 auto}
.pdfpages{flex:1 1 auto;overflow:auto;overscroll-behavior:contain;-webkit-overflow-scrolling:touch;
  padding:8px;display:flex;flex-direction:column;align-items:center;gap:8px;background:var(--card2)}
.pdfpage{display:flex;justify-content:center;max-width:100%}
.pdfpage canvas{max-width:100%;height:auto;display:block;border-radius:4px;
  background:#fff;box-shadow:0 2px 14px rgba(0,0,0,.35)}
.pdfview.zoomed .pdfpage,.pdfview.zoomed .pdfpage canvas{max-width:none}
.pdfph{width:min(100%,620px);aspect-ratio:1/1.414;display:flex;align-items:center;justify-content:center;
  color:var(--muted);font-size:12px;font-variant-numeric:tabular-nums;
  border:1px dashed var(--line);border-radius:6px;background:var(--bg)}
.pdfhint{padding:26px 16px;color:var(--muted);font-size:13px;text-align:center}
@media (max-width:820px){
  .pdfview{width:100%;height:74vh}
  .pdfbar{gap:4px;padding:6px}
  .pdfbar .btn.pdfdl{display:none}
  .pdfpages{padding:4px}
}
.modal-body pre{max-width:min(900px,86vw);max-height:70vh;overflow:auto;margin:0;white-space:pre-wrap;word-break:break-word}
.modal-hint{color:var(--muted);padding:24px;text-align:center}

/* ---------- телефон: дерево в шторке ---------- */
@media (max-width:820px){
  .btn.nav-toggle{display:inline-flex}
  .sidebar{position:fixed;z-index:40;top:0;bottom:0;left:0;width:84vw;max-width:320px;
    padding-top:calc(12px + env(safe-area-inset-top));transform:translateX(-100%);
    transition:transform .18s ease;border-right:1px solid var(--line);
    box-shadow:0 0 32px rgba(0,0,0,.45)}
  body.nav-open .sidebar{transform:none}
  .scrim{display:block;position:fixed;inset:0;z-index:35;background:rgba(0,0,0,.45);
    opacity:0;pointer-events:none;transition:opacity .18s ease}
  body.nav-open .scrim{opacity:1;pointer-events:auto}
  main{padding:16px 14px calc(56px + env(safe-area-inset-bottom))}
}

/* ---------- перетаскивание заметок и корзина ---------- */
/* Клон-строка, следующая за пальцем. */
.drag-ghost{position:fixed;z-index:90;pointer-events:none;display:flex;align-items:center;
  max-width:60vw;overflow:hidden;padding:4px 12px;border-radius:8px;
  border:1px solid var(--accent);background:var(--card);color:var(--text);font-size:14px}
/* Папка-приёмник под пальцем. */
li.folder.drop-hint>.row{background:color-mix(in srgb,var(--accent) 18%,transparent)}
.trash-item{background:var(--card);border:1px solid var(--line);border-radius:var(--radius);
  padding:10px 14px;margin-bottom:10px}
.trash-actions{display:flex;gap:8px;margin-top:8px}
.trash-purge-all{display:flex;flex-wrap:wrap;gap:10px;align-items:center;margin:0 0 14px}
.toolbar form{display:contents}

/* Центрирование содержимого main — в самом конце таблицы: у h1/h2/.card и
   прочих есть свои margin-правила, и при равной специфичности побеждает то,
   что ниже. Если центрирование объявить раньше, заголовки при скрытии
   сайдбара прилипают к левому краю вместо того, чтобы встать по центру. */
main>*{max-width:52rem;margin-left:auto;margin-right:auto}

/* Поля для копирования: textarea должна быть «видимой» для iOS, иначе
   execCommand('copy') молча возвращает false; в диалоге поле показывается
   пользователю, чтобы он мог скопировать вручную. */
.copyarea{position:fixed;left:0;top:0;width:1px;height:1px;opacity:.01;
  border:0;padding:0;margin:0;z-index:-1}
.copyinput{width:100%;font:13px/1.4 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;
  padding:8px 10px;border-radius:8px;border:1px solid var(--line);
  background:var(--card2);color:var(--text)}

/* ---------- карточки ссылок: исходящие и обратные ---------- */
.linkcards{display:grid;grid-template-columns:1fr;gap:12px;margin-top:28px}
@media (min-width:900px){.linkcards{grid-template-columns:1fr 1fr}}
.links-card h3{margin:0 0 8px}
.links-card .lk{margin:6px 0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.lk-missing{color:var(--danger);text-decoration:line-through}

/* ---------- P0/P1: состояния, доступность, тач ---------- */
.status.readonly{color:var(--muted)}
main.loading{opacity:.55;transition:opacity .12s ease}
/* Цель якоря не должна прятаться под липкой панелью */
[data-line],h1,h2,h3,h4,h5,h6{scroll-margin-top:96px}
.markdown table{display:block;overflow-x:auto;max-width:100%}
.markdown pre{overflow-x:auto;max-width:100%}
.markdown img{max-width:100%;height:auto}
:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
.qs-item.sel{background:var(--card2)}
.qs-foot{margin-top:8px;border-top:1px solid var(--line);padding-top:6px}
mark{background:color-mix(in srgb,var(--accent) 35%,transparent);color:inherit;border-radius:3px;padding:0 1px}
.ol-item.active{background:var(--card2);color:var(--text)}
.tab .tabt{display:inline-flex;align-items:center;gap:6px;min-width:0;overflow:hidden}
.tab .tab-name{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
/* Статус сохранения/ошибки — в названии вкладки активной заметки. */
.tab .tabt .status{flex:0 0 auto;font-size:11px;font-weight:300;color:var(--faint);
  max-width:9em;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;
  transition:opacity .25s ease}
.tab .tabt .status.gone{display:none}
.tab .tabt .status.err{color:var(--danger);opacity:.75}
.tab.pinned .pin{opacity:.9}
.statusbar{max-width:52rem;margin:10px auto 0;padding-top:6px;border-top:1px solid var(--line)}
#read.dropzone,.dropzone{outline:2px dashed var(--accent);outline-offset:-6px;border-radius:8px}
@media (prefers-reduced-motion:reduce){
  *{animation:none!important;transition:none!important}
}
/* Тач: строки дерева и кнопки — не меньше 44px по высоте */
@media (pointer:coarse){
  li[data-kind] > .row{min-height:44px}
  .btn{min-height:40px}
  .btn.icon{min-width:40px}
  .tab{height:34px}
  .tab .x{min-width:30px;min-height:30px}
  .dots{opacity:.7;min-width:34px;min-height:34px}
  /* на тач-экранах постоянные §-кнопки не нужны: ссылка на блок — долгое нажатие */
  .blocklink{display:none}
}
/* Мобильный: вкладки — вторым рядом, бренд и «гость» остаются видимыми */
@media (max-width:640px){
  header{flex-wrap:wrap;height:auto;padding-bottom:4px}
  .tabs{order:10;flex:1 1 100%;padding:0}
}

.inline-form{display:inline;margin:0}
.inline-form .btn{width:auto}

/* ---------- единая геометрия кнопок ---------- */
.btn{display:inline-flex;align-items:center;justify-content:center;gap:6px;
  height:32px;padding:0 12px;border-radius:9px;line-height:1;white-space:nowrap;
  font-size:14px;text-decoration:none}
.btn.icon{width:32px;height:32px;padding:0;font-size:16px}
.btn.sm{height:26px;padding:0 9px;font-size:13px}
header .btn{height:32px}
#sb .btn.icon{width:32px}
/* поле поиска в сайдбаре — той же высоты, что кнопки */
.sb-head .sb-search input{height:32px;padding:0 10px;font-size:14px}

/* ---------- файловый менеджер: кнопки, меню, инлайн-переименование ---------- */
.sb-head{display:flex;gap:6px;align-items:center;margin-bottom:8px}
.sb-head .sb-search{margin:0;flex:1}
.btn.icon{padding:4px 9px;line-height:1.2}
.sb-new{font-size:18px;line-height:1}
.sb-foot .sb-new{width:100%;height:36px;justify-content:center;font-size:14px}
li[data-kind]{position:relative}
/* «⋯» лежит поверх правого края строки и не занимает места, пока её не
   видно: название и счётчик файлов стоят у правого края. Появившись, кнопка
   закрывает то, что под ней, — фон совпадает с фоном строки. */
li[data-kind]>.dots{position:absolute;right:2px;top:3px;border:0;background:var(--card);
  color:var(--muted);font-size:16px;line-height:1;padding:2px 4px;border-radius:6px;
  opacity:0;pointer-events:none;cursor:pointer}
li[data-kind]:hover>.dots,li[data-kind]:focus-within>.dots{opacity:1;pointer-events:auto}
li[data-kind]>.dots:hover{background:var(--card2);color:var(--text)}
li[data-kind]>.row.active+.dots{background:color-mix(in srgb,var(--accent) 24%,var(--bg))}
/* На тач-экране кнопка видна всегда, поэтому место под неё оставляем:
   счётчик стоит рядом, а не под ней. */
@media (hover:none){
  li[data-kind]>.dots{opacity:.7;pointer-events:auto}
  li[data-kind]>.row{padding-right:30px}
}
/* Нативный HTML5 drag по <a href> перебивает Pointer Events: браузер шлёт
   pointercancel, и наш перенос умирал сразу после старта. Гасим нативный drag
   и выделение текста — перенос делаем сами. */
#sb .row{-webkit-user-drag:none;user-select:none;-webkit-user-select:none;touch-action:pan-y}
input.rename{width:100%;font:inherit;color:var(--text);background:var(--card2);
  border:1px solid var(--accent);border-radius:6px;padding:2px 6px;outline:none}

.ctxmenu{position:fixed;z-index:120;min-width:200px;padding:6px;border-radius:10px;
  background:var(--card);border:1px solid var(--line);box-shadow:0 12px 32px rgba(0,0,0,.45)}
.ctxmenu .mi{display:block;width:100%;text-align:left;border:0;background:none;color:var(--text);
  font:inherit;padding:7px 10px;border-radius:7px;cursor:pointer}
.ctxmenu .mi:hover,.ctxmenu .mi:focus{background:var(--card2);outline:none}
.ctxmenu .mi.danger{color:var(--danger)}
.ctxmenu .sep{height:1px;background:var(--line);margin:5px 4px}

/* ---------- палитра выделения (кнопка «==») ---------- */
/* Маленькое меню из девяти кружков, как у остальных всплывающих окон:
   тот же --card/--line/радиус/тень, что у .ctxmenu и .outline. */
.hlpalette{position:fixed;z-index:120;display:flex;gap:6px;padding:8px 10px;
  border-radius:10px;background:var(--card);border:1px solid var(--line);
  box-shadow:0 12px 32px rgba(0,0,0,.45);
  opacity:0;transform:translateY(-4px);transition:opacity .12s ease,transform .12s ease}
.hlpalette.in{opacity:1;transform:none}
.hlpalette .hl{width:18px;height:18px;padding:0;border:0;background:none;
  font-size:16px;line-height:18px;border-radius:50%;cursor:pointer;
  display:inline-flex;align-items:center;justify-content:center}
.hlpalette .hl.white,.hlpalette .hl.black{border:1px solid var(--line)}
.hlpalette .hl:hover,.hlpalette .hl.sel{background:var(--card2);transform:scale(1.15)}
@media (prefers-reduced-motion:reduce){
  .hlpalette{transition:none;transform:none}
}

.movelist{max-height:52vh;overflow:auto;display:flex;flex-direction:column;gap:2px;
  border:1px solid var(--line);border-radius:8px;padding:6px}
.moveopt{border:0;background:none;color:var(--text);font:inherit;text-align:left;
  padding:7px 10px;border-radius:7px;cursor:pointer}
.moveopt:hover{background:var(--card2)}
.moveopt.sel{background:color-mix(in srgb,var(--accent) 22%,transparent)}

/* ---------- общий диалог ---------- */
.dlgwrap{position:fixed;inset:0;z-index:130;display:flex;align-items:flex-start;justify-content:center;
  padding:10vh 12px 12px;background:rgba(0,0,0,.5)}
.dlg{width:100%;max-width:560px;background:var(--card);border:1px solid var(--line);
  border-radius:14px;box-shadow:0 24px 60px rgba(0,0,0,.5);overflow:hidden}
.dlghead{padding:12px 16px;border-bottom:1px solid var(--line)}
.dlgbody{padding:14px 16px;max-height:62vh;overflow:auto}
.dlgfoot{display:flex;justify-content:flex-end;gap:8px;padding:12px 16px;border-top:1px solid var(--line)}

/* ---------- toast ---------- */
#toast{position:fixed;left:50%;bottom:calc(18px + env(safe-area-inset-bottom));transform:translateX(-50%);
  z-index:140;display:flex;flex-direction:column;gap:8px;align-items:center;pointer-events:none}
.toast{background:var(--card);border:1px solid var(--line);color:var(--text);padding:8px 14px;
  border-radius:10px;box-shadow:0 8px 24px rgba(0,0,0,.4);font-size:14px;transition:opacity .3s}
.toast.ok{border-color:color-mix(in srgb,var(--accent2) 55%,var(--line))}
.toast.err{border-color:var(--danger)}
.toast.out{opacity:0}

/* ---------- экран заметки: строка заголовка, статус, редактор ---------- */
/* Заголовок — отдельное поле над текстом, не часть markdown. Ширину по
   содержимому задаёт title-mirror (field-sizing на iOS 15.8 нет), поэтому
   статус стоит сразу за названием, а не у правого края. */
.note-head{display:flex;align-items:center;gap:10px;padding:4px 0 8px;
  border-bottom:1px solid var(--line);flex-wrap:nowrap;min-width:0}
.title-wrap{position:relative;display:inline-flex;flex:0 1 auto;min-width:6em;max-width:100%}
.note-head .note-title{width:100%;min-width:0;height:auto;margin:0;padding:0;border:0;
  border-radius:0;background:none;color:var(--text);font:inherit;font-size:1.6rem;font-weight:650;
  line-height:1.25;overflow:hidden;text-overflow:ellipsis}
.note-head .note-title:focus{outline:none;border-bottom:1px solid var(--accent)}
/* Гость и read_only: то же название, но обычный текст — не поле, не в
   порядке табуляции, без каретки и рамки. */
.note-head h1.note-title{display:block;margin:0;padding:0;border:0;background:none;
  color:var(--text);font:inherit;font-size:1.6rem;font-weight:650;line-height:1.25;
  white-space:nowrap;overflow:hidden;text-overflow:ellipsis;cursor:text;user-select:text;
  -webkit-user-select:text}
.title-mirror{position:absolute;left:-9999px;top:0;visibility:hidden;white-space:pre;
  font:inherit;font-size:1.6rem;font-weight:650;line-height:1.25;pointer-events:none}
.note-head .sp{flex:1}
/* Кнопка оглавления — сразу после названия, видна всегда. */
.note-head .ol-btn{flex:0 0 auto;width:30px;min-width:30px;height:30px;padding:0;margin:0;
  border:0;font-size:18px;line-height:1;color:var(--muted);background:none;
  border-radius:8px;opacity:.45;cursor:pointer;transition:opacity .12s ease,background .12s ease}
.note-head .ol-btn:hover,.note-head .ol-btn:focus-visible{
  opacity:1;background:var(--card2);color:var(--text)}
.status{flex:0 0 auto;font-size:13px;font-weight:300;color:var(--faint);
  transition:opacity .25s ease;white-space:nowrap}
.status.gone{opacity:0}
.status.err{color:var(--danger);opacity:.75}
/* Режим — одна надпись внизу экрана. Показывает, что сделает следующий
   клик: «редактировать» → «исходник» → «чтение». Раньше была почти
   прозрачной и её не замечали; теперь — читаемая пилюля на фоне страницы
   (цвета из темы, без color-mix). */
.mode-fab{position:fixed;left:50%;bottom:calc(12px + env(safe-area-inset-bottom));
  transform:translateX(-50%);z-index:30;border:1px solid var(--line);
  background:var(--card);padding:6px 14px;
  min-height:34px;color:var(--text);opacity:.92;font:inherit;font-size:13px;cursor:pointer;
  border-radius:999px;box-shadow:0 2px 10px rgba(0,0,0,.35);
  transition:opacity .15s ease,border-color .15s ease,background-color .15s ease}
.mode-fab:hover,.mode-fab:focus-visible{opacity:1;border-color:var(--accent);color:var(--accent)}
.mode-fab:active{opacity:.85}
/* Экранная клавиатура на iOS: пока фокус в тексте, надпись может оказаться
   поверх набираемого — прячем её, пока текст в фокусе (см. JS). */
.mode-fab.hidden-for-kb{display:none}
@media (hover:none){.mode-fab{opacity:1}}
@media (prefers-reduced-motion: reduce){.mode-fab{transition:none}}
/* «Сохранить» — справа внизу, акцентная, видна только в правке. */
.mode-save{right:14px;left:auto;transform:none;background:var(--accent);color:var(--bg);
  border-color:var(--accent);font-weight:600}
.mode-save:hover,.mode-save:focus-visible{background:var(--accent);color:var(--bg);border-color:var(--accent)}
.fmt-sep{width:1px;align-self:stretch;background:var(--line);margin:2px 4px}
/* Документ целиком: один CodeMirror вместо отрендеренных блоков. Ширина и
   отступы — как у статьи, чтобы при переключении не прыгала колонка. */
.whole-cm{padding:1.2em 0 30vh}
.whole-cm .cm-editor{max-width:52rem}
@media (max-width:820px){.whole-cm{padding:0 0 30vh}}
/* Плавающий тулбар: стоит под шапкой, не уезжает при прокрутке, не сдвигает
   текст (right/left 0, фон под ним). Высота шапки зависит от safe-area, поэтому
   верх считаем от неё же. */
.fmtbar{display:flex;gap:4px;flex-wrap:wrap;align-items:center;
  position:fixed;left:0;right:0;z-index:25;
  top:calc(52px + env(safe-area-inset-top));
  padding:6px 14px;border-bottom:1px solid var(--line);
  background:var(--bg);box-shadow:0 6px 14px -12px rgba(0,0,0,.6)}
.fmtbar[hidden]{display:none}
/* Отступ под плавающий тулбар, чтобы первая строка не пряталась под ним. */
body.edit-mode .notebody{padding-top:44px}
.notebody{position:relative}
/* Редактор растягивается по содержимому (высоту ставит autoGrowEditor в JS):
   иначе у заметки появляется свой внутренний скролл, и прыжок к заголовку
   в конце файла упирается в его предел — заголовок остаётся посередине. */
textarea.editor{display:none;width:100%;min-height:62vh;margin:14px auto 0;max-width:52rem;
  font:13px/1.6 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;color:var(--text);
  background:var(--card);border:1px solid var(--line);border-radius:10px;padding:12px 14px;
  overflow:hidden;resize:none;outline:none;tab-size:2}
textarea.editor:focus{border-color:var(--accent)}
/* Правка на месте: блок остаётся отрисованным, меняется только каретка.
   Ни рамки, ни подложки, ни другого шрифта — как в чтении. */
.markdown.live [data-line]{cursor:text}
[contenteditable="plaintext-only"], [contenteditable="true"]{outline:none}
.markdown.live .inline-edit{caret-color:var(--accent);-webkit-user-select:text;user-select:text}
.markdown.live .inline-edit:focus{outline:none;box-shadow:none}
/* Строку, которую нельзя править в отрендеренном виде (формула, картинка,
   сырой HTML), показываем исходным текстом — тем же шрифтом и размером, что
   в чтении, без рамки и подложки. У блока кода шрифт остаётся моноширинным
   из чтения. */
.markdown.live .inline-raw{white-space:pre-wrap;background:none;border:0;padding:0;margin:2px 0}
.markdown.live .inline-raw br{display:none}
/* Сырой вид списка/цитаты: строки исходника, каждая с новой строки,
   шрифт чтения (у блока кода — моноширинный, как в чтении). */
.markdown.live .inline-raw [data-raw]{white-space:pre-wrap}
.markdown.live .inline-raw.inline-code [data-raw]{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
/* Правка на месте (CodeMirror 6, assets/cm-vault.js): markdown — исходник,
   поэтому правка байт-в-байт. Разметка убывает у строк без каретки; у
   строки с кареткой (.cm-caret-line) она видна исходным текстом — это тег.
   Глубина .cm-hidden-N — ранг: всё невидимое внутри строки каретки снова
   видно, поэтому «#» в «### » на строке каретки остаётся спрятанным. */
.markdown.live .inline-cm .cm-editor{background:none}
.markdown.live .inline-cm .cm-hidden-1{display:none}
.markdown.live .inline-cm .cm-caret-line .cm-hidden-2{display:inline;opacity:.55}
.markdown.live .inline-cm .cm-caret-line .cm-hidden-3{display:inline;opacity:.55}
.markdown.live .inline-cm .cm-caret-line .cm-hidden-4{display:inline;opacity:.55}
.markdown.live .inline-cm .cm-caret-line .cm-hidden-5{display:inline;opacity:.55}
.markdown.live .inline-cm .cm-caret-line .cm-hidden-6,
.markdown.live .inline-cm .cm-caret-line .cm-hidden-7,
.markdown.live .inline-cm .cm-caret-line .cm-hidden-8{display:inline;opacity:.55}
.markdown.live .inline-cm .cm-strong{font-weight:700}
.markdown.live .inline-cm .cm-em{font-style:italic}
.markdown.live .inline-cm .cm-strike{text-decoration:line-through}
.markdown.live .inline-cm .cm-code{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:.92em}
.markdown.live .inline-cm .cm-link{color:var(--accent);text-decoration:none}
.markdown.live .inline-cm .cm-comment{opacity:.55}
.markdown.live .inline-cm .cm-codeblock{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
/* Строка с кареткой: жирный/курсив тоже показываются тегами — читаем ровно
   то, что в файле. */
.markdown.live .inline-cm .cm-caret-line .cm-strong,
.markdown.live .inline-cm .cm-caret-line .cm-em,
.markdown.live .inline-cm .cm-caret-line .cm-strike,
.markdown.live .inline-cm .cm-caret-line .cm-link{font-weight:inherit;font-style:normal;text-decoration:none;color:inherit}
/* iOS Safari зумит страницу, если шрифт поля меньше 16px. */
@media (max-width:820px){.markdown.live .inline-cm .cm-content{font-size:16px;line-height:1.5}}
/* Пустой новый абзац: без текста у него нет высоты, а каретка должна быть
   видна и попадаема. */
.markdown.live .inline-append{min-height:1.6em;margin:0;padding:0}
/* Таблицы: ячейка правится без рамки и подложки; панель операций — под
   таблицей, кнопки не меньше 30×30. */
td.cell-edit,th.cell-edit{outline:none;caret-color:var(--accent);background:transparent}
td.cell-raw{white-space:pre-wrap}
.table-tools{display:flex;gap:6px;flex-wrap:wrap;margin:6px 0 14px}
.table-tools .btn{min-height:30px;min-width:30px}
/* Пустое место под последним блоком: тап по нему добавляет абзац в конец. */
.markdown.live{padding-bottom:30vh}
textarea.live-edit{display:block;width:100%;max-width:52rem;margin:2px 0 10px;padding:0;
  font-family:inherit;font-size:inherit;line-height:inherit;color:var(--text);
  background:none;border:0;border-radius:0;
  outline:none;overflow:hidden;resize:none;tab-size:2}
textarea.live-edit:focus{border-color:var(--accent)}
/* iOS Safari зумит страницу при фокусе на поле со шрифтом меньше 16px. */
@media (max-width:820px){textarea.live-edit{font-size:16px;line-height:1.5}}
.conflictbar{display:flex;gap:8px;margin-top:8px;flex-wrap:wrap}
.outline{display:none;position:fixed;right:14px;top:64px;width:260px;max-height:70vh;overflow:auto;
  background:var(--card);border:1px solid var(--line);border-radius:12px;padding:8px;z-index:60;
  box-shadow:0 12px 32px rgba(0,0,0,.4)}
.outline.show{display:block}
.ol-head{display:flex;align-items:center;justify-content:space-between;gap:8px;
  padding:2px 4px 8px;margin-bottom:6px;border-bottom:1px solid var(--line);
  position:sticky;top:0;background:var(--card)}
.ol-close{height:26px;width:26px;font-size:16px}
.ol-item{display:block;width:100%;text-align:left;border:0;background:none;color:var(--text);
  font:inherit;font-size:13px;padding:4px 8px;border-radius:6px;cursor:pointer}
.ol-item:hover{background:var(--card2)}
@media (max-width:820px){.outline{right:8px;left:8px;width:auto}}

/* Кнопка «ссылка на блок»: появляется при наведении на блок или заголовок. */
#read [data-line],#read h1,#read h2,#read h3,#read h4,#read h5,#read h6{position:relative}
.blocklink{position:absolute;left:-30px;top:2px;border:0;background:none;color:var(--muted);
  font-family:"Apple Symbols","Segoe UI Symbol","Noto Sans Symbols2","Noto Sans Symbols","DejaVu Sans",sans-serif;
  font-size:14px;line-height:1;padding:2px;border-radius:6px;opacity:0;cursor:pointer}
#read [data-line]:hover>.blocklink,#read h1:hover>.blocklink,#read h2:hover>.blocklink,
#read h3:hover>.blocklink,#read h4:hover>.blocklink,#read h5:hover>.blocklink,#read h6:hover>.blocklink,
.blocklink:focus{opacity:.9}
.blocklink:hover{background:var(--card2);color:var(--text)}
@media (max-width:820px){.blocklink{left:auto;right:100%;margin-right:0;padding:0;font-size:13px;opacity:.35}}
@keyframes flashbg{0%{background:color-mix(in srgb,var(--accent) 35%,transparent)}100%{background:transparent}}
.flash{animation:flashbg 1.8s ease-out;border-radius:6px}

/* ---------- вкладки открытых заметок (живут в шапке) ---------- */
.tabs{display:flex;gap:6px;overflow-x:auto;align-items:center;flex:1 1 auto;min-width:0;
  padding:0;scrollbar-width:none}
/* Срезанная вкладка уходит в прозрачность маской, а не цветной накладкой:
   так затухание совпадает с фоном любой темы. Классы ставит updateTabsFade()
   по scrollLeft/scrollWidth. */
.tabs.fade-l{-webkit-mask-image:linear-gradient(90deg,transparent 0,#000 28px,#000 100%);
  mask-image:linear-gradient(90deg,transparent 0,#000 28px,#000 100%)}
.tabs.fade-r{-webkit-mask-image:linear-gradient(90deg,#000 0,#000 calc(100% - 28px),transparent 100%);
  mask-image:linear-gradient(90deg,#000 0,#000 calc(100% - 28px),transparent 100%)}
.tabs.fade-l.fade-r{-webkit-mask-image:linear-gradient(90deg,transparent 0,#000 28px,#000 calc(100% - 28px),transparent 100%);
  mask-image:linear-gradient(90deg,transparent 0,#000 28px,#000 calc(100% - 28px),transparent 100%)}
.tabs::-webkit-scrollbar{display:none}
.tabs:empty{display:none}
.tab{display:inline-flex;align-items:center;gap:6px;height:28px;padding:0 8px;border-radius:8px;
  border:1px solid var(--line);background:var(--card);color:var(--muted);font-size:13px;white-space:nowrap;cursor:pointer}
.tab:hover{color:var(--text)}
.tab.active{color:var(--text);border-color:var(--accent);background:var(--card2)}
.tab.pinned{border-style:dashed}
.tab .x{border:0;background:none;color:inherit;font-size:14px;line-height:1;padding:0 2px;cursor:pointer}
.tab .x:hover{color:var(--danger)}
.tab .pin{font-size:11px;opacity:.7}

/* автодополнение [[ссылок]] */
.ac{position:fixed;z-index:130;min-width:220px;max-height:40vh;overflow:auto;background:var(--card);
  border:1px solid var(--line);border-radius:10px;box-shadow:0 12px 32px rgba(0,0,0,.45);padding:4px}
.ac-item{display:block;width:100%;text-align:left;border:0;background:none;color:var(--text);
  font:inherit;font-size:13px;padding:6px 8px;border-radius:7px;cursor:pointer}
.ac-item:hover,.ac-item.sel{background:var(--card2)}
.ac-item .p{color:var(--muted);font-size:11px}

#editor.dropzone{outline:2px dashed var(--accent);outline-offset:-6px}

/* ---------- палитры (Ctrl+O / Ctrl+P / поиск) ---------- */
.qs-input{width:100%;font:inherit;padding:9px 12px;border-radius:9px;border:1px solid var(--line);
  background:var(--card2);color:var(--text);outline:none;margin-bottom:10px}
.qs-input:focus{border-color:var(--accent)}
.qs-list{display:flex;flex-direction:column;gap:2px;max-height:52vh;overflow:auto}
.qs-item{display:flex;flex-direction:column;gap:1px;width:100%;text-align:left;border:0;
  background:none;color:var(--text);font:inherit;padding:7px 10px;border-radius:8px;cursor:pointer;
  text-decoration:none}
.qs-item:hover,.qs-item:focus{background:var(--card2);outline:none}
.qs-t{font-size:14px}
.qs-p{font-size:12px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}

`
