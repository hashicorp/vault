/**
 * Copyright IBM Corp. 2016, 2026
 * SPDX-License-Identifier: BUSL-1.1
 */

module.exports = function (environment) {
  const policy = {
    'default-src': ["'none'"],
    // HDS uses the first nonce in the CSP meta tag, including in the test environment.
    'style-src': ["'self'"],
    'script-src': ["'self'"],
    'font-src': ["'self'"],
    'connect-src': ["'self'"],
    'img-src': ["'self'", 'data:'],
    'media-src': ["'self'"],
    'form-action': ["'none'"],
  };

  // Segment event pipeline and integration bundle fetches
  policy['connect-src'].push('https://api.segment.io');
  policy['connect-src'].push('https://cdn.segment.com');
  // Amplitude integration bundle — loaded at runtime by Segment from cdn.segment.com
  policy['script-src'].push('https://cdn.segment.com');

  if (environment === 'development' || environment === 'test') {
    // This fixed nonce is for development and tests; production uses per-request nonces.
    policy['style-src'].push("'nonce-ZGV2LW9ubHk='");
  }

  if (environment === 'test') {
    // Test dependencies inject these styles without nonces; update the hashes when their CSS changes.
    policy['style-src'].push(
      // ember-a11y-testing
      "'sha256-0iLwrAVzGkDFNzHvQPoQGPpgL/QjxivL15BdVTYxIiY='",
      // QUnit
      "'sha256-m/C2eVojFwUCSXQMWiYQCGZrEq2c07G/CPSgZYTAmWY='",
      // ember-qunit
      "'sha256-GwGr3U29IKuM1kuGCUrXxIcb4Z5FBRrwL6tXIQUjBxs='",
      // style-loader inserts an empty style before adding its CSS.
      "'sha256-47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU='"
    );
  }

  return {
    delivery: ['header', 'meta'],
    enabled: environment !== 'production',
    failTests: true,
    policy,
    reportOnly: false,
  };
};
