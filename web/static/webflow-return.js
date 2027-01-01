(function () {
  var links = document.querySelectorAll('[data-return-app-link][data-app-link][data-web-fallback]');
  Array.prototype.forEach.call(links, function (link) {
    link.addEventListener('click', function (event) {
      var appLink = link.getAttribute('data-app-link');
      var fallback = link.getAttribute('data-web-fallback');
      if (!appLink || !fallback) {
        return;
      }

      var telegram = window.Telegram && window.Telegram.WebApp;
      if (telegram && typeof telegram.close === 'function') {
        event.preventDefault();
        telegram.close();
        return;
      }

      event.preventDefault();
      var appOpened = false;
      var fallbackTimer;
      var stopFallback = function () {
        appOpened = true;
        window.clearTimeout(fallbackTimer);
      };

      document.addEventListener('visibilitychange', function onVisibilityChange() {
        if (document.hidden) {
          stopFallback();
          document.removeEventListener('visibilitychange', onVisibilityChange);
        }
      });
      window.addEventListener('pagehide', stopFallback, { once: true });

      window.location.href = appLink;
      fallbackTimer = window.setTimeout(function () {
        if (!appOpened) {
          window.location.replace(fallback);
        }
      }, 900);
    });
  });
})();
