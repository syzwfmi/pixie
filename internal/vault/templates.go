package vault

// templates.go — HTML страниц. Стили лежат в style.go и подставляются в шапку
// конкатенацией при сборке шаблона.
//
// Разметка повторяет привычную раскладку Obsidian: слева дерево каталогов,
// справа заметка. На узком экране дерево уезжает в шторку, которую открывает
// кнопка «☰» в шапке.

const vaultTemplates = `{{define "head"}}<!doctype html>
<html lang="ru" data-theme="{{.Theme}}"><head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">
<meta name="theme-color" content="{{.ThemeColor}}">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="robots" content="noindex,nofollow">
<title>{{.Title}}</title>
<link rel="stylesheet" href="{{.Base}}/static/katex.min.css">
<style>` + vaultCSS + `</style>
</head><body data-base="{{.Base}}"{{if .Active}} data-active="{{.Active}}"{{end}}{{if .Guest}} data-guest="1"{{end}}{{if .CanWrite}} data-can-write="1"{{end}}{{if .Caps.Trash}} data-can-trash="1"{{end}}{{if or .Caps.Purge .Caps.Restore}} data-can-purge="1"{{end}}{{if .Caps.ReadTrash}} data-can-read-trash="1"{{end}}>
<header>
  {{if .Logged}}<button class="btn nav-toggle" type="button" id="navbtn" title="показать/скрыть дерево" aria-label="показать или скрыть дерево заметок" aria-controls="sb" aria-expanded="true">☰</button>{{end}}
  <a class="brand" href="{{.Base}}/">{{if .VaultTitle}}{{.VaultTitle}}{{else}}vault{{end}}</a>
  {{if .Guest}}<span class="badge" title="вход без пароля, только чтение">гость</span>{{end}}
  <div class="tabs" id="tabs" aria-label="открытые заметки"></div>
  <span class="sp"></span>
  {{if .Logged}}
    <div class="theme-wrap">
      <button class="btn" type="button" id="theme-btn" title="тема оформления" aria-haspopup="true" aria-expanded="false" aria-controls="theme-menu">тема</button>
      <form class="theme-menu" id="theme-menu" method="post" action="{{.Base}}/theme" hidden>
        <input type="hidden" name="next" value="{{.Base}}/">
        {{range .Themes}}<button type="submit" name="theme" value="{{.ID}}" data-theme-opt="{{.ID}}" data-theme-color="{{.Color}}" aria-checked="{{if eq $.Theme .ID}}true{{else}}false{{end}}"><span class="theme-dot" style="background:{{.Color}}" aria-hidden="true"></span>{{.Label}}</button>{{end}}
      </form>
    </div>
    <form method="post" action="{{.Base}}/logout" class="inline-form"><button class="btn" type="submit" title="выйти">выйти</button></form>
  {{end}}
</header>
{{if .Logged}}<div class="wrap">
<aside class="sidebar" id="sb">
  <div class="sb-head">
    <form class="sb-search" method="get" action="{{.Base}}/search">
      <input type="search" name="q" id="q" placeholder="поиск..." autocomplete="off" aria-label="поиск заметок" title="фильтр по дереву; Enter — поиск по тексту">
    </form>
  </div>
  {{if .Tree}}<ul class="tree" id="tree">{{range .Tree}}{{template "node" .}}{{end}}</ul>{{else}}<ul class="tree" id="tree"></ul><div class="sb-empty">заметок пока нет</div>{{end}}
  {{if or .CanWrite .Caps.ReadTrash}}<div class="sb-foot">{{if .CanWrite}}<button class="btn sb-new" type="button" id="sb-new" title="новая заметка (Ctrl+N)">＋ новая заметка</button>{{end}}{{if .Caps.ReadTrash}}<a class="btn sb-trash" href="{{.Base}}/trash" title="корзина" aria-label="корзина">🗑</a>{{end}}</div>{{end}}
  <div class="sb-resizer" id="sb-resizer" role="separator" aria-orientation="vertical" aria-label="ширина дерева" title="потяните, чтобы изменить ширину" tabindex="0"></div>
</aside>
<div class="scrim" id="scrim"></div>
<main>{{else}}<main class="plain">{{end}}{{end}}

{{define "tree"}}<ul class="tree">{{range .}}{{template "node" .}}{{end}}</ul>{{end}}

{{define "node"}}{{if .Dir}}<li class="folder{{if .Open}} open{{end}}" data-p="{{.Path}}" data-kind="dir">
  <button class="row" type="button" aria-expanded="{{if .Open}}true{{else}}false{{end}}"><span class="tw"></span><span class="nm">{{.Name}}</span>{{if .Files}}<span class="cnt">{{.Files}}</span>{{end}}</button><button class="dots" type="button" title="действия" aria-label="действия с {{.Name}}">⋯</button>
  {{if .Kids}}{{template "tree" .Kids}}{{end}}
</li>{{else}}<li data-p="{{.Path}}" data-kind="file"><a class="row{{if .Active}} active{{end}}" draggable="false" href="{{.URL}}" data-p="{{.Path}}"><span class="tw"></span><span class="nm">{{.Name}}</span></a><button class="dots" type="button" title="действия" aria-label="действия с {{.Name}}">⋯</button></li>{{end}}{{end}}

{{define "foot"}}{{if .Logged}}</main></div>{{else}}
</main>{{end}}
{{if .Logged}}<div class="modal" id="modal" hidden>
  <div class="modal-box" role="dialog" aria-modal="true" aria-label="вложение">
    <div class="modal-bar"><span class="modal-title" id="mtitle"></span>
      <a class="btn" id="mdownload" href="#" download>скачать</a>
      <a class="btn" id="mopen" href="#" target="_blank" rel="noopener">открыть</a>
      <button class="btn" id="mclose" type="button">закрыть</button></div>
    <div class="modal-body" id="mbody"></div>
  </div>
</div>
<script nonce="{{.Nonce}}">
// Вложения открываются поверх страницы, как в Obsidian: картинка, звук,
// видео, pdf или текст — без ухода со страницы и без скачивания.
(function(){
  var modal=document.getElementById('modal');
  if(!modal)return;
  var box=modal.querySelector('.modal-box'), title=document.getElementById('mtitle');
  var body=document.getElementById('mbody'), open=document.getElementById('mopen');
  var down=document.getElementById('mdownload');
  var close=document.getElementById('mclose');
  var IMG=/\.(png|jpe?g|gif|webp|avif|bmp|svg)$/i,
      AUD=/\.(mp3|m4a|aac|ogg|opus|wav|flac)$/i,
      VID=/\.(mp4|webm|mov|m4v)$/i,
      PDF=/\.pdf$/i,
      TXT=/\.(txt|log|csv|json|ya?ml|md|markdown)$/i;

  function el(tag,attrs){var n=document.createElement(tag);for(var k in attrs)n.setAttribute(k,attrs[k]);return n;}
  function basePath(){return document.body.getAttribute('data-base')||'';}

  // Лёгкий просмотр PDF: pdf.js тянет страницы range-запросами, а не весь
  // файл. На канале Funnel 200-300 КБ/с это разница между «открылось» и
  // «висит минуту». Скрипт вьюера грузится лениво — только при первом PDF.
  var pdfLib=null, pdfLoading=null;
  function loadPDF(){
    if(pdfLib)return Promise.resolve(pdfLib);
    if(pdfLoading)return pdfLoading;
    pdfLoading=new Promise(function(res,rej){
      var s=document.createElement('script');
      s.src=basePath()+'/static/pdf.min.js';
      s.onload=function(){
        if(!window.pdfjsLib){rej(new Error('pdfjsLib нет'));return;}
        window.pdfjsLib.GlobalWorkerOptions.workerSrc=basePath()+'/static/pdf.worker.min.js';
        pdfLib=window.pdfjsLib;res(pdfLib);
      };
      s.onerror=function(){rej(new Error('pdf.js не загрузился'));};
      document.head.appendChild(s);
    });
    return pdfLoading;
  }

  // Один документ на модалку: при закрытии его надо destroy(), иначе pdf.js
  // продолжает докачивать файл в фоне (проверено: 94 range-запроса на 6 МБ).
  var pdfCleanup=null;

  function renderPDF(name,url,body){
    var view=el('div',{});view.className='pdfview';
    var bar=el('div',{});bar.className='pdfbar';
    function bbtn(txt,title){
      var b=el('button',{type:'button',title:title||txt});b.className='btn pg';b.textContent=txt;return b;
    }
    var prev=bbtn('‹','предыдущая страница'), next=bbtn('›','следующая страница');
    var num=el('input',{type:'text',inputmode:'numeric',value:'1'});
    num.className='pdfnum';num.setAttribute('aria-label','номер страницы');
    var totalEl=el('span',{});totalEl.className='pdftotal';totalEl.textContent='/ 0';
    var zOut=bbtn('−','мельче'), zIn=bbtn('+','крупнее'), full=bbtn('⤢','на весь экран');
    var down=el('a',{href:url,target:'_blank',rel:'noopener'});down.className='btn pdfdl';down.textContent='скачать';
    [prev,num,totalEl,next,zOut,zIn,full].forEach(function(x){bar.appendChild(x);});
    var sp=el('span',{});sp.className='sp';bar.appendChild(sp);bar.appendChild(down);

    var pages=el('div',{});pages.className='pdfpages';
    view.appendChild(bar);view.appendChild(pages);body.appendChild(view);

    var hint=el('div',{});hint.className='pdfhint';hint.textContent='открываю страницы…';
    pages.appendChild(hint);

    var doc=null, io=null, total=0, cur=1, zoom=1, slots=[], done=[], tick=0;

    function setInfo(n){num.value=n;totalEl.textContent='/ '+(total||0);}
    function makePH(n){
      var ph=el('div',{});ph.className='pdfph';ph.setAttribute('data-p',n);ph.textContent=n;return ph;
    }
    // Слот — плейсхолдер или уже нарисованная страница на её месте: при ленивой
    // подгрузке страницы приходят не по порядку, и append в конец их перемешал.
    function place(n,node){
      var old=slots[n-1];
      if(old&&old.parentNode){old.parentNode.replaceChild(node,old);}else{pages.appendChild(node);}
      slots[n-1]=node;
    }
    function renderAt(n){
      if(!doc||done[n-1])return;
      var ph=slots[n-1];
      done[n-1]=true;
      doc.getPage(n).then(function(page){
        var vw=pages.clientWidth||700;
        var base=(vw-24)/page.getViewport({scale:1}).width;
        var s=Math.max(0.15,Math.min(4,base*zoom));
        var vp=page.getViewport({scale:s});
        var wrap=el('div',{});wrap.className='pdfpage';
        var cv=el('canvas',{});
        cv.width=Math.max(1,Math.floor(vp.width));cv.height=Math.max(1,Math.floor(vp.height));
        wrap.appendChild(cv);
        place(n,wrap);
        view.classList.toggle('zoomed',zoom>1.001);
        page.render({canvasContext:cv.getContext('2d'),viewport:vp}).promise.catch(function(){});
      },function(){done[n-1]=false;if(ph)ph.textContent='страница '+n+' не открылась';});
    }
    function rebuild(){ // после смены зума: всё в плейсхолдеры, видимое перерисуется
      done=[];
      for(var i=1;i<=total;i++){
        var ph=makePH(i);place(i,ph);
        if(io)io.observe(ph);else renderAt(i);
      }
      setInfo(cur);
    }
    function goTo(n){
      if(!total)return;
      n=Math.max(1,Math.min(total,n));
      cur=n;setInfo(n);
      if(!done[n-1])renderAt(n);
      var s=slots[n-1];if(!s)return;
      var r=s.getBoundingClientRect(), pr=pages.getBoundingClientRect();
      pages.scrollTop+=(r.top-pr.top)-6;
      pages.scrollLeft=0;
    }
    function fromScroll(){
      if(!total)return 1;
      var line=pages.getBoundingClientRect().top+pages.clientHeight*0.35, best=1;
      for(var i=0;i<total;i++){
        var r=slots[i].getBoundingClientRect();
        if(r.bottom>line){best=i+1;break;}
      }
      return best;
    }
    function onScroll(){
      if(tick)return;
      tick=requestAnimationFrame(function(){tick=0;var n=fromScroll();if(n!==cur){cur=n;setInfo(n);}});
    }
    function onKey(e){
      if(modal.hidden)return;
      if(e.key==='ArrowRight'||e.key==='PageDown'){e.preventDefault();goTo(cur+1);}
      else if(e.key==='ArrowLeft'||e.key==='PageUp'){e.preventDefault();goTo(cur-1);}
    }
    function syncFull(){
      var on=view.classList.contains('max');
      if(on&&view.requestFullscreen){view.requestFullscreen().catch(function(){});}
      else if(!on&&document.fullscreenElement){document.exitFullscreen().catch(function(){});}
      if(done[cur-1]){done[cur-1]=false;renderAt(cur);}
    }
    prev.onclick=function(){goTo(cur-1);};
    next.onclick=function(){goTo(cur+1);};
    num.onchange=function(){goTo(parseInt(num.value,10)||cur);};
    num.onkeydown=function(e){if(e.key==='Enter'){e.preventDefault();num.blur();num.onchange();}};
    zOut.onclick=function(){zoom=Math.max(0.5,zoom-0.25);rebuild();};
    zIn.onclick=function(){zoom=Math.min(2.5,zoom+0.25);rebuild();};
    full.onclick=function(){view.classList.toggle('max');syncFull();};
    document.addEventListener('fullscreenchange',function(){
      if(!document.fullscreenElement)view.classList.remove('max');
    });
    pages.addEventListener('scroll',onScroll);
    document.addEventListener('keydown',onKey);

    pdfCleanup=function(){
      document.removeEventListener('keydown',onKey);
      pages.removeEventListener('scroll',onScroll);
      if(io){io.disconnect();io=null;}
      if(doc){try{doc.destroy();}catch(e){}doc=null;}
    };

    loadPDF().then(function(lib){
      // disableStream: без него pdf.js держит полный поток и качает весь файл
      // параллельно с range-запросами (проверено: 6 МБ на 6-МБ PDF).
      // С ним он отменяет полный запрос сразу после заголовков.
      return lib.getDocument({url:url,disableAutoFetch:true,disableStream:true,rangeChunkSize:65536}).promise;
    }).then(function(d){
      doc=d;total=d.numPages;
      hint.remove();
      io=('IntersectionObserver' in window)?new IntersectionObserver(function(es){
        es.forEach(function(e){
          if(!e.isIntersecting)return;
          var t=e.target, n=+t.getAttribute('data-p');
          io.unobserve(t);renderAt(n);
        });
      },{root:pages,rootMargin:'500px'}):null;
      for(var i=1;i<=total;i++){
        var ph=makePH(i);slots[i-1]=ph;pages.appendChild(ph);
        if(io)io.observe(ph);else renderAt(i);
      }
      setInfo(1);
    }).catch(function(){
      hint.remove();
      var f=el('iframe',{src:url,title:name});f.className='pdf';
      pages.appendChild(f);
    });
  }

  function openFile(name,url){
    title.textContent=name;
    open.href=url;
    if(down)down.href=url+(url.indexOf('?')>=0?'&':'?')+'download=1';
    if(pdfCleanup){pdfCleanup();pdfCleanup=null;}
    body.innerHTML='';
    var node=null;
    if(IMG.test(name)){node=el('img',{src:url,alt:name});}
    else if(AUD.test(name)){node=el('audio',{src:url,controls:'',autoplay:''});node.controls=true;}
    else if(VID.test(name)){node=el('video',{src:url,controls:'',playsinline:''});node.controls=true;}
    else if(PDF.test(name)){renderPDF(name,url,body);}
    else if(TXT.test(name)){
      node=el('pre',{});node.textContent='загрузка…';
      fetch(url,{credentials:'same-origin'})
        .then(function(r){if(!r.ok)throw new Error(r.status);return r.text();})
        .then(function(t){node.textContent=t;})
        .catch(function(){node.textContent='Не открылось. Нажмите «открыть».';});
    } else {
      node=el('div',{});node.className='modal-hint';
      node.textContent='Этот формат не показывается на странице. Нажмите «открыть».';
    }
    if(node)body.appendChild(node);
    modal.hidden=false;
    document.body.classList.add('modal-open');
    if(close)close.focus();
  }
  function hide(){
    if(pdfCleanup){pdfCleanup();pdfCleanup=null;}
    modal.hidden=true;
    body.innerHTML='';
    document.body.classList.remove('modal-open');
  }

  // Чекбоксы задач: клик меняет один символ в .md (сервер), поэтому состояние
  // переживает перезагрузку и уезжает на другие устройства синхронизацией.
  // Без права записи (гость, режим read-only) не молчим: возвращаем галочку
  // и говорим, почему она не переключилась.
  document.addEventListener('change',function(e){
    var cb=e.target;
    if(!cb||cb.type!=='checkbox'||!cb.hasAttribute('data-task'))return;
    // Основная логика — в vault.js: в правке она меняет #editor.value,
    // в чтении обновляет mod после /api/task (иначе следующее сохранение
    // получало ложный конфликт версий).
    if(window.vault&&window.vault.toggleTask){window.vault.toggleTask(cb);return;}
    if(document.body.getAttribute('data-can-write')!=='1'){
      cb.checked=!cb.checked;
      if(window.vault&&window.vault.toast)window.vault.toast('Только чтение: задачу не изменить','err');
      return;
    }
    var path=document.body.getAttribute('data-active')||'';
    var want=cb.checked;
    var fd=new URLSearchParams();
    fd.set('path',path);fd.set('n',cb.getAttribute('data-task'));fd.set('checked',want?'1':'0');
    fetch(basePath()+'/api/task',{method:'POST',credentials:'same-origin',
      headers:{'Content-Type':'application/x-www-form-urlencoded'},body:fd})
      .then(function(r){if(!r.ok)throw new Error('http '+r.status);})
      .catch(function(){cb.checked=!want;});
  });
  document.addEventListener('click',function(e){
    var a=e.target.closest('a');
    var url=null,name=null;
    if(a){
      var href=a.getAttribute('href')||'';
      if(href.indexOf('/files/')<0)return;
      url=href;
      name=a.getAttribute('data-p')||decodeURIComponent(href.split('/').pop());
    } else if(e.target.tagName==='IMG'&&/\/files\//.test(e.target.getAttribute('src')||'')){
      url=e.target.getAttribute('src');
      name=decodeURIComponent(url.split('/').pop());
    } else return;
    e.preventDefault();
    openFile(name,url);
  });
  close.addEventListener('click',hide);
  modal.addEventListener('click',function(e){if(e.target===modal||e.target===box)hide();});
  document.addEventListener('keydown',function(e){if(e.key==='Escape'&&!modal.hidden)hide();});
})();
</script>{{end}}
{{if .Logged}}<script nonce="{{.Nonce}}">
// Формулы (KaTeX), графики (блоки code.language-chart) и кнопки «копировать»
// у блочного кода: всё лениво — только когда на странице есть что рисовать.
// window.enhance вызывается и из превью редактора, чтобы всё это работало и там.
(function(){
  var base=document.body.getAttribute('data-base')||'';
  function loadScript(src,ok){
    var s=document.createElement('script');
    s.src=src;s.onload=ok;s.onerror=function(){};
    document.head.appendChild(s);
  }
  function renderMath(root){
    var els=root.querySelectorAll('.math');
    if(!els.length)return;
    loadScript(base+'/static/katex.min.js',function(){
      els.forEach(function(elm){
        if(elm.getAttribute('data-rendered'))return;
        elm.setAttribute('data-rendered','1');
        var tex=elm.textContent;
        try{katex.render(tex,elm,{displayMode:elm.classList.contains('display'),throwOnError:false});}catch(e){}
      });
    });
  }
  // Мини-парсер YAML из плагина obsidian-charts: type, labels:[], series
  // (- title: / data: []), tension, beginAtZero. Полный YAML не нужен.
  function parseChartSpec(t){
    var spec={series:[]},cur=null;
    t.split(/\r?\n/).forEach(function(raw){
      var line=raw.trim(),m;
      if(!line)return;
      if((m=line.match(/^-\s+title:\s*(.*)$/))){cur={title:m[1].replace(/^["']|["']$/g,''),data:[]};spec.series.push(cur);return;}
      if((m=line.match(/^-\s+data:\s*\[(.*)\]\s*$/))){if(cur)cur.data=nums(m[1]);return;}
      if((m=line.match(/^data:\s*\[(.*)\]\s*$/))){if(cur)cur.data=nums(m[1]);else spec.data=nums(m[1]);return;}
      if((m=line.match(/^([\w-]+):\s*(.*)$/))){
        var k=m[1],v=m[2].trim();
        if(k==='series')return;
        if(/^\[.*\]$/.test(v))v=nums(v.slice(1,-1));
        else{var n=+v;v=(v!==''&&!isNaN(n))?n:v.replace(/^["']|["']$/g,'');}
        spec[k]=v;
      }
    });
    function nums(s){return s.split(',').map(function(x){x=x.trim().replace(/^["']|["']$/g,'');return x!==''&&!isNaN(+x)?+x:x;});}
    if(!spec.series.length&&spec.data)spec.series=[{title:'',data:spec.data}];
    return spec.series.length?spec:null;
  }
  var PALETTE=['#7aa2f7','#9ece6a','#e0af68','#f7768e','#bb9af7','#7dcfff','#73daca'];
  function renderCharts(root){
    var blocks=root.querySelectorAll('pre code.language-chart');
    if(!blocks.length)return;
    loadScript(base+'/static/chart.umd.min.js',function(){
      blocks.forEach(function(code){
        var pre=code.parentElement;
        if(pre.getAttribute('data-charted'))return;
        pre.setAttribute('data-charted','1');
        var spec;
        try{spec=parseChartSpec(code.textContent);}catch(e){spec=null;}
        if(!spec||typeof Chart==='undefined')return;
        var box=document.createElement('div');box.className='chartbox';
        var cv=document.createElement('canvas');
        box.appendChild(cv);
        pre.parentNode.replaceChild(box,pre);
        var ds=spec.series.map(function(s,i){
          var c=PALETTE[i%PALETTE.length];
          return {label:s.title||('series '+(i+1)),data:s.data,
            borderColor:c,backgroundColor:c+'2e',fill:spec.type!=='line'||spec.series.length===1,
            tension:spec.tension!=null?spec.tension:.3,pointRadius:spec.type==='line'?2:undefined};
        });
        var cs=getComputedStyle(document.documentElement);
        var grid=cs.getPropertyValue('--line')||'#252c38';
        var tick=cs.getPropertyValue('--muted')||'#8b94a7';
        new Chart(cv,{type:spec.type||'line',
          data:{labels:spec.labels||spec.series[0].data.map(function(_,i){return i+1;}),datasets:ds},
          options:{responsive:true,maintainAspectRatio:false,
            plugins:{legend:{labels:{color:tick,boxWidth:12}}},
            scales:{x:{ticks:{color:tick},grid:{color:grid}},y:{ticks:{color:tick},grid:{color:grid},
              beginAtZero:spec.beginAtZero===true}}}});
      });
    });
  }
  // Кнопка «копировать» у блочного кода (pre>code): инлайн-код в абзацах не
  // трогаем, pre вне .markdown (просмотр файла в модалке) — тоже.
  function codeCopy(root){
    var inArticle=root.matches&&root.matches('.markdown');
    var pres=root.querySelectorAll(inArticle?'pre':'.markdown pre');
    pres.forEach(function(pre){
      if(!pre.querySelector('code')||pre.querySelector('.codecopy'))return;
      var btn=document.createElement('button');
      btn.type='button';btn.className='codecopy';btn.textContent='копировать';
      btn.addEventListener('click',function(){
        var code=pre.querySelector('code'), txt=code?code.textContent:'';
        var done=function(){
          btn.textContent='скопировано';
          setTimeout(function(){btn.textContent='копировать';},1500);
        };
        // Safari без navigator.clipboard — запасной путь через textarea.
        var fallback=function(){
          var ta=document.createElement('textarea');
          ta.value=txt;ta.style.position='fixed';ta.style.opacity='0';
          document.body.appendChild(ta);ta.select();
          try{document.execCommand('copy');done();}catch(e){}
          document.body.removeChild(ta);
        };
        if(navigator.clipboard&&navigator.clipboard.writeText)
          navigator.clipboard.writeText(txt).then(done,fallback);
        else fallback();
      });
      pre.appendChild(btn);
    });
  }
  function enhance(root){renderMath(root);renderCharts(root);codeCopy(root);}
  window.enhance=enhance;
  enhance(document);
})();
</script>{{end}}


{{if .Logged}}<script src="{{.Base}}/static/vaultkit.js?v={{.AssetVer}}" defer></script>
<script src="{{.Base}}/static/vault.js?v={{.AssetVer}}" defer></script>
<script src="{{.Base}}/static/cm-vault.js?v={{.AssetVer}}" defer></script>
<script src="{{.Base}}/static/cm-whole.js?v={{.AssetVer}}" defer></script>{{end}}
</body></html>{{end}}

{{define "index"}}{{template "head" .}}
<h1>Заметки{{if .Count}} <span class="muted small" style="font-weight:400">· {{.Count}}</span>{{end}}</h1>
{{if .Err}}<div class="notice err">{{.Err}}</div>{{end}}
{{if not .Recent}}<div class="blank">Пока пусто. Нажмите «＋», чтобы создать первую заметку,<br>или положите .md в папку vault по SSH.</div>{{end}}
{{if .Recent}}<div class="group"><h2>недавние</h2></div>{{end}}
{{range .Recent}}
<a class="note-row" href="{{.URL}}">
  <span class="t">{{.Title}}</span>
  <span class="meta">{{if .Dir}}{{.Dir}} · {{end}}{{ago .Mod}} · {{size .Size}}</span>
</a>
{{end}}
{{template "foot" .}}{{end}}

{{define "note"}}{{template "head" .}}
{{if .Note}}
<div class="note-head">
  <span class="title-wrap">
    {{if .CanWrite}}<input id="note-title" class="note-title" type="text" value="{{.Note.Title}}" aria-label="название заметки"
      autocomplete="off" autocapitalize="sentences" spellcheck="false">{{else}}<h1 class="note-title" id="note-title">{{.Note.Title}}</h1>{{end}}
    <span class="title-mirror" id="title-mirror" aria-hidden="true"></span>
  </span>
  <button class="btn icon ol-btn" type="button" id="ol-btn" title="оглавление" aria-label="оглавление заметки"
    aria-expanded="false" aria-controls="outline">≡</button>
  <span class="sp"></span>
</div>
<span class="status{{if .CanWrite}} ok{{else}} readonly{{end}}" id="status" role="status" aria-live="polite" hidden>{{if .CanWrite}}сохранено{{else}}только чтение{{end}}</span>
{{if .CanWrite}}
<button class="mode-fab mode-save" type="button" id="save-btn" aria-label="сохранить" title="сохранить (Ctrl+S)" hidden>сохранить</button>
<button class="mode-fab" type="button" id="mode-btn" aria-label="редактировать" title="редактировать">редактировать</button>
<div class="fmtbar" id="fmtbar" hidden aria-label="форматирование">
  <button class="btn icon fmt-toggle" type="button" title="предпросмотр или исходник" aria-label="предпросмотр или исходник" id="fmt-source">исходник</button>
  <span class="fmt-sep" aria-hidden="true"></span>
  <button class="btn icon fmt-toggle" type="button" title="документ целиком" aria-label="документ целиком" id="fmt-whole">документ</button>
  <span class="fmt-sep" aria-hidden="true"></span>
  <button class="btn icon" type="button" data-fmt="b" title="жирный (Ctrl+B)" aria-label="жирный"><b>B</b></button>
  <button class="btn icon" type="button" data-fmt="i" title="курсив (Ctrl+I)" aria-label="курсив"><i>I</i></button>
  <button class="btn icon" type="button" data-fmt="s" title="зачёркнутый" aria-label="зачёркнутый"><s>S</s></button>
  <button class="btn icon" type="button" data-fmt="h" title="заголовок" aria-label="заголовок">H</button>
  <button class="btn icon" type="button" data-fmt="code" title="код" aria-label="код">&lt;/&gt;</button>
  <button class="btn icon" type="button" data-fmt="link" title="ссылка (Ctrl+K)" aria-label="ссылка">🔗</button>
  <button class="btn icon" type="button" data-fmt="highlight" title="выделение" aria-label="выделение">==</button>
  <button class="btn icon" type="button" data-fmt="quote" title="цитата" aria-label="цитата">❝</button>
  <button class="btn icon" type="button" data-fmt="ul" title="маркированный список" aria-label="маркированный список">•</button>
  <button class="btn icon" type="button" data-fmt="task" title="задача" aria-label="задача">☐</button>
</div>
{{end}}
<div class="notebody">
  <article class="markdown" id="read">{{.Note.HTML}}</article>
  {{if .CanWrite}}<textarea id="editor" class="editor" spellcheck="false" autocapitalize="off" autocorrect="off"
    aria-label="markdown заметки" data-path="{{.Note.Path}}" data-mod="{{.Note.Mod}}" data-mode="read">{{.Note.Raw}}</textarea>{{end}}
  <aside class="outline" id="outline" aria-label="оглавление заметки"></aside>
</div>
{{if .Note.Empty}}<div class="notice">Заметка пустая{{if .CanWrite}} — нажмите «правка», чтобы написать текст{{end}}.</div>{{end}}
<div class="linkcards" id="linkcards">
{{if .Note.Outgoing}}
<div class="card links-card">
  <h3>Исходящие ссылки</h3>
  {{range .Note.Outgoing}}<div class="lk">{{if .Missing}}<span class="lk-missing" title="цель не найдена">{{.Title}}</span>{{else}}<a href="{{.URL}}">{{.Title}}</a>{{end}}{{if .Embed}} <span class="badge">вложение</span>{{end}}</div>{{end}}
</div>
{{end}}
{{if .Note.Backlinks}}
<div class="card links-card backlinks">
  <h3>Сюда ссылаются</h3>
  {{range .Note.Backlinks}}<div class="lk"><a href="{{.URL}}">{{.Title}}</a>{{if .Dir}} <span class="muted small">{{.Dir}}</span>{{end}}</div>{{end}}
</div>
{{end}}
</div>
{{else}}
<div class="notice err">{{.Err}}</div>
<div class="blank"><a href="{{.Base}}/">← ко всем заметкам</a></div>
{{end}}
{{template "foot" .}}{{end}}

{{define "edit"}}{{template "head" .}}
<div class="toolbar">
  <a class="btn" href="{{.Note.URL}}">← к заметке</a>
  <button class="btn primary" type="submit" form="f" id="save">сохранить</button>
  <button class="btn" type="button" id="prev">просмотр</button>
</div>
{{if .Notice}}<div class="notice">{{.Notice}}</div>{{end}}
{{if .Err}}<div class="notice err">{{.Err}}</div>{{end}}
<form id="f" method="post" action="{{.Base}}/save">
  <input type="hidden" name="path" value="{{.Note.Path}}">
  <label for="ta">{{.Note.Path}}</label>
  <textarea id="ta" name="content" spellcheck="false" autocapitalize="off" autocorrect="off" data-path="{{.Note.Path}}">{{.Raw}}</textarea>
</form>
<article class="markdown" id="preview"></article>
<script nonce="{{.Nonce}}">
(function(){
  var ta=document.getElementById('ta'), prev=document.getElementById('preview');
  var btn=document.getElementById('prev'), form=document.getElementById('f');
  var base=document.body.getAttribute('data-base')||'';
  var shown=false;
  form.addEventListener('submit',function(){window.__saved=true;});
  document.addEventListener('keydown',function(e){
    if((e.metaKey||e.ctrlKey)&&(e.key==='s'||e.key==='S')){e.preventDefault();form.submit();}
  });
  btn.addEventListener('click',function(){
    if(shown){prev.style.display='none';ta.style.display='';btn.textContent='просмотр';shown=false;return;}
    btn.disabled=true;btn.textContent='рендер…';
    var body=new URLSearchParams();
    body.set('path',ta.getAttribute('data-path')||'');
    body.set('content',ta.value);
    fetch(base+'/api/preview',{method:'POST',credentials:'same-origin',
      headers:{'Content-Type':'application/x-www-form-urlencoded'},body:body})
      .then(function(r){if(!r.ok)throw new Error('http '+r.status);return r.json();})
      .then(function(j){
        prev.innerHTML=j.html;prev.style.display='block';ta.style.display='none';
        btn.textContent='правка';shown=true;btn.disabled=false;
        if(window.enhance)window.enhance(prev);
      })
      .catch(function(){btn.textContent='просмотр';btn.disabled=false;});
  });
})();
</script>
{{template "foot" .}}{{end}}

{{define "new"}}{{template "head" .}}
<h1>Новая заметка</h1>
{{if .Err}}<div class="notice err">{{.Err}}</div>{{end}}
<form method="post" action="{{.Base}}/new">
  <div class="field">
    <label for="p">путь (папка необязательна)</label>
    <input type="text" id="p" name="path" placeholder="Папка/Название заметки" autocomplete="off" autocapitalize="sentences" autofocus>
  </div>
  <button class="btn primary" type="submit">создать</button>
  <a class="btn" href="{{.Base}}/">отмена</a>
</form>
{{template "foot" .}}{{end}}

{{define "trash"}}{{template "head" .}}
<h1>Корзина</h1>
{{if and .Caps.Trash (not .Caps.Purge)}}<div class="notice muted small">Эта учётная запись может удалять заметки в корзину и возвращать их обратно, но не очищать корзину навсегда.</div>{{end}}
{{if .Err}}<div class="notice err">{{.Err}}</div>{{end}}
{{if and .Caps.Purge .Trash}}<form class="trash-purge-all" method="post" action="{{.Base}}/trash/empty" data-confirm="Очистить корзину? Все файлы будут удалены навсегда, вернуть их нельзя."><button class="btn danger" type="submit">очистить корзину</button><span class="muted small">безвозвратно удалит все файлы из корзины</span></form>{{end}}
{{if not .Trash}}<div class="blank">Корзина пуста. Удалённые заметки попадают сюда.</div>{{end}}
{{range .Trash}}
<div class="trash-item">
  <a href="{{.URL}}" target="_blank" rel="noopener">{{.Path}}</a>
  <div class="meta muted small">удалено {{ago .Mod}} · {{size .Size}}</div>
  <div class="trash-actions">
    {{if $.Caps.Restore}}<form method="post" action="{{$.Base}}/restore"><input type="hidden" name="path" value="{{.Path}}"><button class="btn" type="submit">восстановить</button></form>{{end}}
    {{if $.Caps.Purge}}<form method="post" action="{{$.Base}}/purge" data-confirm="Удалить навсегда?"><input type="hidden" name="path" value="{{.Path}}"><button class="btn danger" type="submit">удалить навсегда</button></form>{{end}}
  </div>
</div>
{{end}}
{{template "foot" .}}{{end}}

{{define "search"}}{{template "head" .}}
<h1>Поиск</h1>
<form class="searchbar" method="get" action="{{.Base}}/search">
  <input type="search" name="q" value="{{.Query}}" placeholder="слово или фраза" autocomplete="off">
  <button class="btn" type="submit">найти</button>
</form>
<div class="muted small" style="margin-bottom:14px"><code>слово:бас</code> — искать целое слово по тексту заметок; несколько слов через пробел — в заметке должны быть все</div>
{{if .Query}}
  {{if .Hits}}<div class="muted small" style="margin-bottom:12px">найдено: {{len .Hits}}</div>{{end}}
  {{range .Hits}}
  <a class="hit" style="display:block" href="{{.URL}}{{if and (not .File) .Line}}#L{{.Line}}{{end}}">
    <div class="t">{{.Title}}{{if .File}} <span class="badge" title="файл-вложение">файл</span>{{end}}</div>
    <div class="line">{{if .File}}файл в vault{{else if .Line}}строка {{.Line}}{{else}}совпадение по названию{{end}}{{if .Text}}: {{.Text}}{{end}}</div>
  </a>
  {{else}}
  <div class="blank">Ничего не нашлось.</div>
  {{end}}
{{else}}
  <div class="blank">Введите запрос.</div>
{{end}}
{{template "foot" .}}{{end}}

{{define "login"}}{{template "head" .}}
<div class="login">
  <h1>вход в веб-vault</h1>
  {{if .Err}}<div class="notice err" style="margin-top:16px">{{.Err}}</div>{{end}}
  <form method="post" action="{{.Base}}/login">
    {{if .Next}}<input type="hidden" name="next" value="{{.Next}}">{{end}}
    <div class="field">
      <label for="u">пользователь</label>
      <input type="text" id="u" name="user" value="{{.User}}" autocomplete="username" autocapitalize="off" autocorrect="off" {{if .Locked}}disabled{{end}}>
    </div>
    <div class="field">
      <label for="pw">пароль</label>
      <input type="password" id="pw" name="password" autocomplete="current-password" {{if .Locked}}disabled{{end}}>
    </div>
    <div class="login-btns">
      <button class="btn primary" type="submit" {{if .Locked}}disabled{{end}}>войти</button>
    
    </div>
  </form>
  {{if .GuestAllowed}}<form method="post" action="{{.Base}}/guest" style="margin-top:10px">
    {{if .Next}}<input type="hidden" name="next" value="{{.Next}}">{{end}}
    <button class="btn guest" type="submit" style="width:100%">войти как гость</button>
  </form>{{end}}
</div>
{{if and .Err (not .Locked)}}<script nonce="{{.Nonce}}">
// Сообщение «Неверный логин или пароль» уходит само: через 5 секунд плавно
// гаснет и схлопывается, страница остаётся. При locked (429) скрипт не
// добавляется вовсе — там ошибка важная, поле задизейблено.
(function(){
  var n=document.querySelector('.notice.err');
  if(!n)return;
  setTimeout(function(){
    // Высоту фиксируем до старта перехода: с auto на 0 transition не работает.
    n.style.height=n.offsetHeight+'px';
    n.style.overflow='hidden';
    n.style.transition='opacity .4s ease, height .35s ease .4s, margin .35s ease .4s, padding .35s ease .4s, border-width 0s .4s';
    void n.offsetHeight; // фиксируем стартовые значения, чтобы transition сработал
    n.style.opacity='0';
    n.style.height='0';
    n.style.margin='0';
    n.style.padding='0';
    n.style.borderWidth='0';
    setTimeout(function(){n.style.visibility='hidden';},800);
  },5000);
})();
</script>{{end}}
{{template "foot" .}}{{end}}
`
