document.addEventListener('DOMContentLoaded', function () {
  var tabs = document.querySelectorAll('.sheet-tab');
  var panes = document.querySelectorAll('.sheet-pane');
  if (tabs.length && panes.length) {
    tabs.forEach(function (tab) {
      tab.addEventListener('click', function () {
        var target = tab.dataset.sheetTarget;
        tabs.forEach(function (t) {
          t.classList.toggle('active', t.dataset.sheetTarget === target);
        });
        panes.forEach(function (p) {
          p.classList.toggle('active', p.dataset.sheetIndex === target);
        });
      });
    });
  }

  var copyBtn = document.getElementById('copyCodeBtn');
  var editorArea = document.getElementById('editorTextarea');
  if (copyBtn) {
    copyBtn.addEventListener('click', async function () {
      var text = '';
      if (editorArea) {
        text = editorArea.value;
      } else {
        var cells = document.querySelectorAll('.code-line-text');
        text = Array.from(cells).map(function (c) {
          return c.textContent === ' ' ? '' : c.textContent;
        }).join('\n');
      }
      try {
        await navigator.clipboard.writeText(text);
        copyBtn.textContent = 'Скопировано';
      } catch (e) {
        var ta = document.createElement('textarea');
        ta.value = text;
        document.body.appendChild(ta);
        ta.select();
        document.execCommand('copy');
        document.body.removeChild(ta);
        copyBtn.textContent = 'Скопировано';
      }
      setTimeout(function () {
        copyBtn.textContent = 'Копировать';
      }, 1500);
    });
  }

  var previewPane = document.getElementById('previewPane');
  var editorPane = document.getElementById('editorPane');
  var toggleEditBtn = document.getElementById('toggleEditBtn');
  var editorCancelBtn = document.getElementById('editorCancelBtn');
  var editorForm = document.getElementById('editorForm');
  var editorSaveBtn = document.getElementById('editorSaveBtn');
  var editorStatus = document.getElementById('editorStatus');
  var editorStats = document.getElementById('editorStats');
  var viewerMeta = document.getElementById('viewerMeta');

  if (previewPane && editorPane && toggleEditBtn && editorForm && editorArea) {
    var savedValue = editorArea.value;
    var savedSinceLoad = false;

    function isDirty() {
      return editorArea.value !== savedValue;
    }

    function updateStats() {
      var val = editorArea.value;
      var lineCount = val === '' ? 1 : val.split('\n').length;
      if (editorStats) {
        editorStats.textContent = lineCount + ' строк · ' + val.length + ' симв.';
      }
    }
    updateStats();

    function setEditMode(active) {
      if (!active) {
        if (isDirty() && !confirm('Есть несохранённые изменения. Закрыть редактор без сохранения?')) {
          return;
        }
        if (savedSinceLoad) {
          var url = new URL(window.location.href);
          url.searchParams.delete('edit');
          window.location.href = url.toString();
          return;
        }
        editorArea.value = savedValue;
        editorStatus.textContent = '';
        updateStats();
      }
      previewPane.classList.toggle('hidden', active);
      editorPane.classList.toggle('hidden', !active);
      toggleEditBtn.textContent = active ? 'Просмотр' : 'Редактировать';
      if (active) {
        editorArea.focus();
      }
    }

    toggleEditBtn.addEventListener('click', function () {
      var currentlyEditing = !editorPane.classList.contains('hidden');
      setEditMode(!currentlyEditing);
    });

    if (editorCancelBtn) {
      editorCancelBtn.addEventListener('click', function () {
        setEditMode(false);
      });
    }

    editorArea.addEventListener('input', function () {
      updateStats();
      editorStatus.textContent = isDirty() ? 'Есть несохранённые изменения' : '';
    });

    editorArea.addEventListener('keydown', function (e) {
      if (e.key === 'Tab') {
        e.preventDefault();
        var start = editorArea.selectionStart;
        var end = editorArea.selectionEnd;
        var val = editorArea.value;
        editorArea.value = val.substring(0, start) + '\t' + val.substring(end);
        editorArea.selectionStart = editorArea.selectionEnd = start + 1;
        editorArea.dispatchEvent(new Event('input'));
      }
    });

    async function saveFile() {
      editorStatus.textContent = 'Сохранение...';
      if (editorSaveBtn) editorSaveBtn.disabled = true;
      try {
        var res = await fetch('/save', {
          method: 'POST',
          headers: { 'X-Requested-With': 'XMLHttpRequest' },
          body: new URLSearchParams(new FormData(editorForm))
        });
        if (res.status === 401) {
          window.location.href = '/login';
          return;
        }
        if (!res.ok) {
          editorStatus.textContent = await res.text();
          return;
        }
        var data = await res.json();
        savedValue = editorArea.value;
        savedSinceLoad = true;
        editorStatus.textContent = 'Сохранено';
        if (viewerMeta && data.size && data.mod_time) {
          var fmt = viewerMeta.dataset.format || '';
          var lineCount = savedValue === '' ? 1 : savedValue.split('\n').length;
          viewerMeta.textContent = fmt + ' · ' + lineCount + ' строк · ' + data.size + ' · ' + data.mod_time;
        }
      } catch (err) {
        editorStatus.textContent = 'Ошибка сохранения';
      } finally {
        if (editorSaveBtn) editorSaveBtn.disabled = false;
      }
    }

    editorForm.addEventListener('submit', function (e) {
      e.preventDefault();
      saveFile();
    });

    window.addEventListener('keydown', function (e) {
      if ((e.ctrlKey || e.metaKey) && (e.key === 's' || e.key === 'S')) {
        if (!editorPane.classList.contains('hidden')) {
          e.preventDefault();
          saveFile();
        }
      }
    });

    window.addEventListener('beforeunload', function (e) {
      if (!editorPane.classList.contains('hidden') && isDirty()) {
        e.preventDefault();
        e.returnValue = '';
      }
    });
  }

  var convBtn = document.getElementById('viewerConvertBtn');
  var convModal = document.getElementById('convertModal');
  var convClose = document.getElementById('convertCloseBtn');
  var convSelect = document.getElementById('convertTargetSelect');
  var convMode = document.getElementById('convertModeInput');
  var convForm = document.getElementById('convertForm');
  var convStatus = document.getElementById('convertStatus');

  if (convBtn && convModal && convSelect && convForm) {
    convBtn.addEventListener('click', function () {
      var targets = (convBtn.dataset.targets || '').split(',').filter(Boolean);
      if (!targets.length) return;
      convStatus.textContent = '';
      convSelect.innerHTML = '';
      targets.forEach(function (ext) {
        var opt = document.createElement('option');
        opt.value = ext;
        opt.textContent = '.' + ext.toUpperCase();
        convSelect.appendChild(opt);
      });
      convModal.classList.add('active');
    });

    convClose.addEventListener('click', function () {
      convModal.classList.remove('active');
    });
    convModal.addEventListener('click', function (e) {
      if (e.target === convModal) convModal.classList.remove('active');
    });
    window.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') convModal.classList.remove('active');
    });

    convForm.querySelectorAll('[data-convert-mode]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        convMode.value = btn.dataset.convertMode || 'save';
      });
    });

    convForm.addEventListener('submit', async function (e) {
      if (convMode.value === 'download') {
        convModal.classList.remove('active');
        return;
      }
      e.preventDefault();
      convStatus.textContent = 'Конвертация...';
      try {
        var res = await fetch('/convert', {
          method: 'POST',
          headers: { 'X-Requested-With': 'XMLHttpRequest' },
          body: new URLSearchParams(new FormData(convForm))
        });
        if (res.status === 401) {
          window.location.href = '/login';
          return;
        }
        if (!res.ok) {
          convStatus.textContent = await res.text();
          return;
        }
        var data = await res.json();
        convStatus.textContent = 'Сохранено: ' + (data.file || 'готово');
      } catch (err) {
        convStatus.textContent = 'Ошибка конвертации';
      }
    });
  }
});
