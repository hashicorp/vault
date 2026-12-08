/**
 * Copyright IBM Corp. 2016, 2025
 * SPDX-License-Identifier: BUSL-1.1
 */

import { module, test } from 'qunit';
import { setupRenderingTest } from 'vault/tests/helpers';
import { render } from '@ember/test-helpers';
import { hbs } from 'ember-cli-htmlbars';

const selectors = {
  versionDisplay: '[data-test-footer-version]',
  upgradeLink: '[data-test-footer-upgrade-link]',
  docsLink: '[data-test-footer-documentation-link]',
  supportLink: '[data-test-footer-support-link]',
};

module('Integration | Component | app-footer', function (hooks) {
  setupRenderingTest(hooks);

  hooks.beforeEach(function () {
    this.versionSvc = this.owner.lookup('service:version');
    this.permissionsSvc = this.owner.lookup('service:permissions');
    // Default to non-root (most users should not see the support link)
    this.permissionsSvc.isRoot = false;
  });

  test('it renders a sane default', async function (assert) {
    await render(hbs`<AppFooter />`);
    assert.dom(selectors.versionDisplay).hasText('Vault', 'Vault without version by default');
    assert.dom(selectors.upgradeLink).hasText('Upgrade to Vault Enterprise', 'upgrade link shows');
    assert.dom(selectors.docsLink).hasText('Documentation', 'displays docs link');
    assert.dom(selectors.supportLink).doesNotExist('support link is hidden for non-admins');
  });

  test('it renders for community version', async function (assert) {
    this.versionSvc.version = '1.15.1';
    this.versionSvc.type = 'community';
    await render(hbs`<AppFooter />`);
    assert.dom(selectors.versionDisplay).hasText('Vault 1.15.1', 'Vault shows version when available');
    assert.dom(selectors.upgradeLink).hasText('Upgrade to Vault Enterprise', 'upgrade link shows');
    assert.dom(selectors.docsLink).hasText('Documentation', 'displays docs link');
    assert.dom(selectors.supportLink).doesNotExist('support link is hidden for non-admin community users');
  });

  test('it renders for ent version', async function (assert) {
    this.versionSvc.version = '1.15.1+hsm';
    this.versionSvc.type = 'enterprise';
    await render(hbs`<AppFooter />`);
    assert.dom(selectors.versionDisplay).hasText('Vault 1.15.1+hsm', 'shows version when available');
    assert.dom(selectors.upgradeLink).doesNotExist('upgrade link not shown');
    assert.dom(selectors.docsLink).hasText('Documentation', 'displays docs link');
    assert.dom(selectors.supportLink).doesNotExist('support link is hidden for non-admin enterprise users');
  });

  test('it shows support link for root/admin users', async function (assert) {
    this.permissionsSvc.isRoot = true;
    await render(hbs`<AppFooter />`);
    assert
      .dom(selectors.supportLink)
      .hasText('Support', 'support link is visible for admin users')
      .hasAttribute('href', 'https://www.ibm.com/mysupport/s/?language=en_US', 'support link points to the IBM support portal');
  });

  test('support link is not shown for non-root enterprise users', async function (assert) {
    this.versionSvc.version = '1.15.1+ent';
    this.versionSvc.type = 'enterprise';
    this.permissionsSvc.isRoot = false;
    await render(hbs`<AppFooter />`);
    assert.dom(selectors.supportLink).doesNotExist('support link is not shown for non-admin users');
  });
});
