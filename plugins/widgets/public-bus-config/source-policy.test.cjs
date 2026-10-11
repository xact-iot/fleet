const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { runInNewContext } = require('node:vm');

function widget() {
  let Widget;
  runInNewContext(readFileSync(`${__dirname}/public-bus-config.js`, 'utf8'), {
    HTMLElement: class {
      attachShadow() { this.shadowRoot = { innerHTML: '', querySelector: () => null }; }
    },
    window: { XACT: { registerWidget(_meta, type) { Widget = type; } } },
  });
  const app = new Widget();
  app.permissions = { read: true, manage: true };
  app.bind = () => {};
  app.status = { active: true, sources: [], feeds: [] };
  return app;
}

test('driver panel keeps enrollment and assignments without source configuration', () => {
  const app = widget();
  app.status.sources = [{ id: 'feed', purpose: 'demo', enabled: true }];
  const html = app.driverPanel(true);
  assert.match(html, /data-action="enroll-phone"/);
  assert.match(html, /data-action="assignment"/);
  assert.doesNotMatch(html, /data-source=|data-enrollment="source_id"|Enable source|Disable source|Live data sources/);
  app.render();
  assert.match(app.shadowRoot.innerHTML, />Drivers<\/button>/);
  assert.doesNotMatch(app.shadowRoot.innerHTML, /Data Sources/);
});

test('feed attribution comes from deployment metadata and is escaped and deduplicated', () => {
  const app = widget();
  app.status.feeds = [
    { id: 'operator', attribution: 'Provided by <Operator> & partners' },
    { id: 'second', attribution: 'Provided by <Operator> & partners' },
  ];
  app.render();
  const html = app.shadowRoot.innerHTML;
  assert.equal(html.match(/Provided by &lt;Operator&gt; &amp; partners/g).length, 1);
  assert.doesNotMatch(html, /Provided by <Operator>/);
});

test('feed names alone do not add attribution', () => {
  const app = widget();
  app.status.feeds = [{ id: 'feed' }];
  app.render();
  assert.doesNotMatch(app.shadowRoot.innerHTML, /<p class="footnote">/);
});
