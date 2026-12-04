// Editor behaviour: shows only the fields an action type uses, and keeps the
// phone preview in step with the form. The page works without it.
(function () {
  var form = document.getElementById('editor');
  var preview = document.getElementById('preview');
  if (!form || !preview) { return; }

  function val(slot, name) {
    var el = slot.querySelector('[data-field="' + name + '"]');
    return el ? el.value : '';
  }

  function bubble(cls, text) {
    var b = document.createElement('div');
    b.className = 'bubble ' + cls;
    b.appendChild(document.createTextNode(text));
    return b;
  }

  function extra(b, cls, text) {
    var s = document.createElement('span');
    s.className = cls;
    s.textContent = text;
    b.appendChild(s);
  }

  function render() {
    var kw = form.elements.keywords.value.trim();
    preview.textContent = '';
    preview.appendChild(bubble('comment', kw || 'any comment'));
    form.querySelectorAll('.slot').forEach(function (slot) {
      var kind = slot.querySelector('[data-kind]').value;
      slot.querySelectorAll('.field').forEach(function (f) {
        f.hidden = kind === '' || f.getAttribute('data-for').split(' ').indexOf(kind) < 0;
      });
      if (!kind) { return; }
      var b;
      if (kind === 'public_reply') {
        b = bubble('reply', val(slot, 'text'));
      } else if (kind === 'follow_gate') {
        b = bubble('dm', val(slot, 'ask_text'));
        extra(b, 'pbtn', val(slot, 'done_title'));
      } else if (kind === 'greeting') {
        b = bubble('dm', val(slot, 'text'));
        extra(b, 'pbtn', val(slot, 'button_title'));
      } else {
        b = bubble('dm', val(slot, 'text'));
        extra(b, 'plink', val(slot, 'url'));
      }
      preview.appendChild(b);
    });
  }

  form.addEventListener('input', render);
  form.addEventListener('change', render);
  render();
})();
