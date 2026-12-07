/**
 * Zero-Auth Google Workspace MCP: one-time setup.
 *
 *   1. Replace the SETUP block below with the one printed on your server by
 *        gws-mcp-ctl apps-script https://<your-hostname>
 *   2. Choose "setup" in the function menu at the top of the editor and click Run.
 *      Accept the permissions (your own script: Advanced -> Go to ... -> Allow).
 *
 * setup() copies these values into Script Properties, checks the connection to
 * your server and to the Google APIs, and installs the 1-minute sync trigger.
 * It is safe to run again. When you paste a newer version of this file later,
 * the values stay in Script Properties, so you can leave the block empty.
 * (You can also set BACKEND_URL, SYNC_SECRET and BRIDGE_WEBAPP_SECRET by hand
 * under Project Settings -> Script Properties instead.)
 */
var SETUP = {
  BACKEND_URL: '',          // https://<your-hostname>, no path
  SYNC_SECRET: '',          // 64 hex characters from the server
  BRIDGE_WEBAPP_SECRET: ''  // optional: enables the fast Web App bridge
};

/** One-time setup: stores the settings, checks everything, starts syncing. Safe to re-run. */
function setup() {
  var props = PropertiesService.getScriptProperties();
  var given = (typeof SETUP === 'object' && SETUP) || {};
  ['BACKEND_URL', 'SYNC_SECRET', 'BRIDGE_WEBAPP_SECRET'].forEach(function (k) {
    var v = String(given[k] || '').trim();
    if (k === 'BACKEND_URL') v = v.replace(/\/+$/, '');
    if (v && !/^<.*>$/.test(v)) props.setProperty(k, v);
  });
  var all = props.getProperties();
  if (!all.BACKEND_URL || !all.SYNC_SECRET) {
    throw new Error('BACKEND_URL and SYNC_SECRET are not set. On your server run ' +
      '"gws-mcp-ctl apps-script https://<your-hostname>", paste the SETUP block it prints over the one ' +
      'at the top of Setup.gs (or of gws-mcp.gs), save, and run setup again.');
  }
  readConfig_(all); // validates both values with a clear message

  console.log('Step 1/3: checking the connection to ' + String(all.BACKEND_URL).replace(/\/+$/, ''));
  testBackendConnectivity();

  if (typeof testWorkspaceApis === 'function') {
    console.log('Step 2/3: checking the Google APIs (a FAILED line only affects that service)');
    testWorkspaceApis();
  } else {
    console.log('Step 2/3: skipped (Workspace.gs is not in this project, so only Gmail is available)');
  }

  console.log('Step 3/3: installing the sync trigger');
  installTrigger();

  console.log([
    'Setup complete. Gmail starts syncing within a minute (the last ' + allDefaults_().INITIAL_SYNC_DAYS +
      ' days first; run startBackfill for older mail).',
    all.BRIDGE_WEBAPP_SECRET
      ? 'Optional: Deploy -> New deployment -> Web app (Execute as: Me, Who has access: Anyone), then on the server run ' +
        '"gws-mcp-ctl webapp <the /exec URL>" for fast Drive/Docs/attachment calls.'
      : 'Drive, Docs and attachment requests ride on the 1-minute trigger. See the README to enable the faster Web App bridge.'
  ].join('\n'));
}
