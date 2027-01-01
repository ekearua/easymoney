(function () {
  var input = document.querySelector('[data-bill-search]');
  var rows = Array.prototype.slice.call(document.querySelectorAll('[data-bill-list] [data-bill-row]'));
  var countEl = document.querySelector('[data-bill-count]');
  var emptyEl = document.querySelector('[data-bill-empty]');

  if (!input || !rows.length) {
    return;
  }

  function filterCategories() {
    var query = (input.value || '').trim().toLowerCase();
    var visible = 0;

    rows.forEach(function (row) {
      var keywords = (row.getAttribute('data-cat-name') || '').toLowerCase();
      var matches = !query || keywords.indexOf(query) !== -1;
      row.hidden = !matches;
      if (matches) {
        visible += 1;
      }
    });

    if (countEl) {
      countEl.textContent = visible + (visible === 1 ? ' category' : ' categories');
    }
    if (emptyEl) {
      emptyEl.hidden = visible !== 0;
    }
  }

  input.addEventListener('input', filterCategories);
  filterCategories();
})();
