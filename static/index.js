document.addEventListener('DOMContentLoaded', function () {
  var currentDir = document.body.dataset.dir || '';
  var currentSource = document.body.dataset.source || 'local';
  var fileInput = document.getElementById('fileInput');
  var pickBtn = document.getElementById('pickBtn');
  var autoConvertSelect = document.getElementById('autoConvertSelect');
  var dropOverlay = document.getElementById('dropOverlay');
  var progressWrap = document.getElementById('progressWrap');
  var progressBar = document.getElementById('progressBar');
  var progressText = document.getElementById('progressText');
  var progressPct = document.getElementById('progressPct');

  var reloadBtn = document.getElementById('reloadPageBtn');
  if (reloadBtn) {
    reloadBtn.addEventListener('click', function () {
      window.location.reload();
    });
  }

  if (autoConvertSelect) {
    try {
      var savedRule = localStorage.getItem('cloud_autoconvert');
      if (savedRule !== null && autoConvertSelect.querySelector('option[value="' + savedRule + '"]')) {
        autoConvertSelect.value = savedRule;
      }
    } catch (e) {}

    autoConvertSelect.addEventListener('change', function () {
      try {
        localStorage.setItem('cloud_autoconvert', autoConvertSelect.value);
      } catch (e) {}
    });
  }

  var gdriveBtn = document.getElementById('gdriveBtn');
  var gdriveModal = document.getElementById('gdriveModal');
  var gdriveCloseBtn = document.getElementById('gdriveCloseBtn');
  var gdriveQuotaVal = document.getElementById('gdriveQuotaVal');
  var gdriveEmailVal = document.getElementById('gdriveEmailVal');
  var gdriveConnVal = document.getElementById('gdriveConnVal');
  var gdriveCfgVal = document.getElementById('gdriveCfgVal');

  if (gdriveBtn && gdriveModal) {
    gdriveBtn.addEventListener('click', async function () {
      gdriveModal.classList.add('active');
      if (gdriveQuotaVal) gdriveQuotaVal.textContent = 'загрузка...';
      try {
        var res = await fetch('/api/google/status', {
          headers: { 'X-Requested-With': 'XMLHttpRequest' }
        });
        if (res.ok) {
          var st = await res.json();
          if (gdriveCfgVal) gdriveCfgVal.textContent = st.configured ? 'credentials.json найден' : 'не настроен';
          if (gdriveConnVal) gdriveConnVal.textContent = st.connected ? 'подключён' : 'не привязан';
          if (gdriveEmailVal) gdriveEmailVal.textContent = st.email || '—';
          if (gdriveQuotaVal) {
            if (st.quota_used && st.quota_limit) {
              gdriveQuotaVal.textContent = st.quota_used + ' / ' + st.quota_limit;
            } else if (st.quota_used) {
              gdriveQuotaVal.textContent = st.quota_used;
            } else {
              gdriveQuotaVal.textContent = '—';
            }
          }
        }
      } catch (e) {
        if (gdriveQuotaVal) gdriveQuotaVal.textContent = '—';
      }
    });
    if (gdriveCloseBtn) {
      gdriveCloseBtn.addEventListener('click', function () {
        gdriveModal.classList.remove('active');
      });
    }
    gdriveModal.addEventListener('click', function (e) {
      if (e.target === gdriveModal) gdriveModal.classList.remove('active');
    });
  }

  var convertModal = document.getElementById('convertModal');
  var convertCloseBtn = document.getElementById('convertCloseBtn');
  var convertSourceName = document.getElementById('convertSourceName');
  var convertPathInput = document.getElementById('convertPathInput');
  var convertModeInput = document.getElementById('convertModeInput');
  var convertTargetSelect = document.getElementById('convertTargetSelect');
  var convertStatus = document.getElementById('convertStatus');
  var convertForm = document.getElementById('convertForm');

  if (convertModal && convertForm) {
    document.querySelectorAll('.convert-btn').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var targets = (btn.dataset.targets || '').split(',').filter(Boolean);
        if (!targets.length) return;
        convertSourceName.textContent = btn.dataset.name || '';
        convertPathInput.value = btn.dataset.path || '';
        convertStatus.textContent = '';
        convertTargetSelect.innerHTML = '';
        targets.forEach(function (ext) {
          var opt = document.createElement('option');
          opt.value = ext;
          opt.textContent = '.' + ext.toUpperCase();
          convertTargetSelect.appendChild(opt);
        });
        convertModal.classList.add('active');
      });
    });

    if (convertCloseBtn) {
      convertCloseBtn.addEventListener('click', function () {
        convertModal.classList.remove('active');
      });
    }
    convertModal.addEventListener('click', function (e) {
      if (e.target === convertModal) convertModal.classList.remove('active');
    });

    convertForm.querySelectorAll('[data-convert-mode]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        convertModeInput.value = btn.dataset.convertMode || 'save';
      });
    });

    convertForm.addEventListener('submit', async function (e) {
      if (convertModeInput.value === 'download') {
        convertModal.classList.remove('active');
        return;
      }
      e.preventDefault();
      convertStatus.textContent = 'Конвертация...';
      try {
        var res = await fetch('/convert', {
          method: 'POST',
          headers: { 'X-Requested-With': 'XMLHttpRequest' },
          body: new URLSearchParams(new FormData(convertForm))
        });
        if (res.status === 401) {
          window.location.href = '/login';
          return;
        }
        if (!res.ok) {
          convertStatus.textContent = await res.text();
          return;
        }
        window.location.reload();
      } catch (err) {
        convertStatus.textContent = 'Ошибка конвертации';
      }
    });
  }

  var jwtBtn = document.getElementById('jwtBtn');
  var jwtModal = document.getElementById('jwtModal');
  var jwtCloseBtn = document.getElementById('jwtCloseBtn');
  var jwtTokenBox = document.getElementById('jwtTokenBox');
  var jwtCopyBtn = document.getElementById('jwtCopyBtn');
  var jwtRefreshBtn = document.getElementById('jwtRefreshBtn');
  var jwtStatus = document.getElementById('jwtStatus');
  var jwtJti = document.getElementById('jwtJti');
  var jwtExp = document.getElementById('jwtExp');
  var jwtCurl = document.getElementById('jwtCurl');

  function updateCurlExample(token) {
    if (jwtCurl) {
      jwtCurl.textContent = 'curl -H "Authorization: Bearer ' + token + '" ' + window.location.origin + '/api/me';
    }
  }
  if (jwtTokenBox) updateCurlExample(jwtTokenBox.value);

  if (jwtBtn && jwtModal) {
    jwtBtn.addEventListener('click', function () {
      if (jwtStatus) jwtStatus.textContent = '';
      jwtModal.classList.add('active');
    });
    if (jwtCloseBtn) {
      jwtCloseBtn.addEventListener('click', function () {
        jwtModal.classList.remove('active');
      });
    }
    jwtModal.addEventListener('click', function (e) {
      if (e.target === jwtModal) jwtModal.classList.remove('active');
    });
  }

  window.addEventListener('keydown', function (e) {
    if (e.key === 'Escape') {
      if (jwtModal) jwtModal.classList.remove('active');
      if (convertModal) convertModal.classList.remove('active');
      if (gdriveModal) gdriveModal.classList.remove('active');
    }
  });

  if (jwtCopyBtn && jwtTokenBox) {
    jwtCopyBtn.addEventListener('click', async function () {
      try {
        await navigator.clipboard.writeText(jwtTokenBox.value);
        jwtStatus.textContent = 'Скопировано';
      } catch (e) {
        jwtTokenBox.select();
        document.execCommand('copy');
        jwtStatus.textContent = 'Скопировано';
      }
    });
  }

  if (jwtRefreshBtn && jwtTokenBox) {
    jwtRefreshBtn.addEventListener('click', async function () {
      jwtStatus.textContent = 'Обновление...';
      try {
        var res = await fetch('/token/refresh', {
          method: 'POST',
          headers: { 'X-Requested-With': 'XMLHttpRequest' }
        });
        if (!res.ok) throw new Error('HTTP ' + res.status);
        var data = await res.json();
        jwtTokenBox.value = data.token;
        jwtJti.textContent = data.jti;
        jwtExp.textContent = data.expires_at;
        updateCurlExample(data.token);
        jwtStatus.textContent = 'Токен обновлён';
      } catch (err) {
        jwtStatus.textContent = 'Ошибка обновления';
      }
    });
  }

  if (pickBtn && fileInput) {
    pickBtn.addEventListener('click', function () {
      fileInput.click();
    });
    fileInput.addEventListener('change', function () {
      if (fileInput.files.length > 0) uploadFiles(fileInput.files);
    });
  }

  document.querySelectorAll('.delete-form').forEach(function (form) {
    form.addEventListener('submit', function (e) {
      var name = form.dataset.name || 'этот объект';
      var promptText = form.dataset.trash === '1'
        ? 'Переместить «' + name + '» в корзину Google Диска?'
        : 'Удалить «' + name + '»?';
      if (!confirm(promptText)) {
        e.preventDefault();
      }
    });
  });

  if (pickBtn && dropOverlay) {
    var dragCounter = 0;
    window.addEventListener('dragenter', function (e) {
      e.preventDefault();
      dragCounter++;
      dropOverlay.classList.add('active');
    });
    window.addEventListener('dragover', function (e) {
      e.preventDefault();
    });
    window.addEventListener('dragleave', function (e) {
      e.preventDefault();
      dragCounter--;
      if (dragCounter <= 0) {
        dragCounter = 0;
        dropOverlay.classList.remove('active');
      }
    });
    window.addEventListener('drop', function (e) {
      e.preventDefault();
      dragCounter = 0;
      dropOverlay.classList.remove('active');
      if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length > 0) {
        uploadFiles(e.dataTransfer.files);
      }
    });
  }

  function uploadFiles(files) {
    var formData = new FormData();
    for (var i = 0; i < files.length; i++) {
      formData.append('files', files[i]);
    }

    var params = new URLSearchParams();
    params.set('dir', currentDir);
    if (currentSource === 'gdrive') {
      params.set('source', 'gdrive');
    }
    if (autoConvertSelect && autoConvertSelect.value) {
      params.set('autoconvert', autoConvertSelect.value);
    }

    var xhr = new XMLHttpRequest();
    xhr.open('POST', '/upload?' + params.toString(), true);
    xhr.setRequestHeader('X-Requested-With', 'XMLHttpRequest');

    progressWrap.style.display = 'block';
    progressBar.style.width = '0%';
    progressText.textContent = 'Подготовка...';
    progressPct.textContent = '0%';

    xhr.upload.onprogress = function (e) {
      if (e.lengthComputable) {
        var pct = Math.round((e.loaded / e.total) * 100);
        var loadedMB = (e.loaded / 1048576).toFixed(1);
        var totalMB = (e.total / 1048576).toFixed(1);
        progressBar.style.width = pct + '%';
        progressText.textContent = 'Загрузка (' + loadedMB + ' / ' + totalMB + ' MB)';
        progressPct.textContent = pct + '%';
      }
    };

    xhr.onload = function () {
      if (xhr.status === 401) {
        window.location.href = '/login';
        return;
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        progressText.textContent = 'Готово';
        progressPct.textContent = '100%';
        window.location.reload();
      } else {
        progressText.textContent = 'Ошибка: ' + (xhr.responseText || xhr.status);
      }
    };

    xhr.onerror = function () {
      progressText.textContent = 'Сетевая ошибка при загрузке';
    };

    xhr.send(formData);
  }
});
