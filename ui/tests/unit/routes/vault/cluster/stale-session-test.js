/**
 * Copyright IBM Corp. 2026
 * SPDX-License-Identifier: BUSL-1.1
 */

import { module, test } from 'qunit';
import { setupTest } from 'ember-qunit';
import sinon from 'sinon';

module('Unit | Route | vault/cluster/auth stale sessions', function (hooks) {
  setupTest(hooks);

  hooks.beforeEach(function () {
    this.auth = this.owner.lookup('service:auth');
    this.auth.setCluster('1');
    this.setSessions = (sessions) => {
      Object.entries(sessions).forEach(([key, token]) => this.auth.setTokenData(key, { token }));
      this.auth.set('tokens', this.auth.getTokensFromStorage());
    };
  });

  hooks.afterEach(function () {
    this.auth.getTokensFromStorage().forEach((key) => this.auth.removeTokenData(key));
  });

  module('vault/cluster/auth', function (hooks) {
    hooks.beforeEach(function () {
      this.route = this.owner.lookup('route:vault/cluster/auth');
      sinon.stub(this.route.version, 'fetchFeatures').resolves();
      sinon.stub(this.route.router, 'replaceWith');
    });

    test('it clears stale sessions for the cluster when there is no usable token', async function (assert) {
      this.setSessions({ 'vault-okta☃1': '', 'vault-okta☃2': 'other-cluster' });
      await this.route.beforeModel();
      assert.deepEqual(this.auth.tokens, ['vault-okta☃2'], 'only the other cluster session remains');
      assert.true(this.route.router.replaceWith.notCalled, 'does not redirect');
    });

    test('it keeps the session and redirects when there is a usable token', async function (assert) {
      this.setSessions({ 'vault-okta☃1': 'valid' });
      await this.route.beforeModel();
      assert.deepEqual(this.auth.tokens, ['vault-okta☃1'], 'session is kept');
      assert.true(this.route.router.replaceWith.calledOnce, 'redirects away from the login route');
    });
  });

  module('vault/cluster/logout', function (hooks) {
    hooks.beforeEach(function () {
      this.route = this.owner.lookup('route:vault/cluster/logout');
      sinon.stub(this.route.router, 'replaceWith');
    });

    test('it removes the current session and leftover sessions for the cluster on logout', async function (assert) {
      this.setSessions({
        'vault-okta☃1': 'current',
        'vault-userpass☃1': 'stale',
        'vault-okta☃2': 'other-cluster',
      });
      this.auth.setTokenData('vault-okta☃1', { token: 'current', loggedInAt: 2 });
      this.auth.setTokenData('vault-userpass☃1', { token: 'stale', loggedInAt: 1 });
      await this.route.beforeModel({ to: { queryParams: {} } });
      assert.deepEqual(this.auth.tokens, ['vault-okta☃2'], 'only the other cluster session remains');
    });
  });
});
