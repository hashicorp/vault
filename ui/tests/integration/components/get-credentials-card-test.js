/**
 * Copyright IBM Corp. 2016, 2025
 * SPDX-License-Identifier: BUSL-1.1
 */

import { module, test } from 'qunit';
import { setupRenderingTest } from 'vault/tests/helpers';
import { click, fillIn, render, typeIn } from '@ember/test-helpers';
import { clickTrigger } from 'ember-power-select/test-support/helpers';
import { hbs } from 'ember-cli-htmlbars';
import sinon from 'sinon';
import { GENERAL } from 'vault/tests/helpers/general-selectors';

module('Integration | Component | get-credentials-card', function (hooks) {
  setupRenderingTest(hooks);

  hooks.beforeEach(function () {
    this.router = this.owner.lookup('service:router');
    this.router.transitionTo = sinon.stub();
    this.set('options', [
      { id: '10-static', name: '10-static' },
      { id: '10', name: '10' },
    ]);
    this.set('title', 'Get Credentials');
    this.set('searchLabel', 'Role to use');
  });

  hooks.afterEach(function () {
    this.router.transitionTo.reset();
  });

  test('it shows a disabled button when no item is selected', async function (assert) {
    assert.expect(2);
    await render(
      hbs`<GetCredentialsCard @title={{this.title}} @searchLabel={{this.searchLabel}} @placeholder="Search for a role..." @options={{this.options}} />`
    );
    assert.dom(GENERAL.button('Get credentials')).isDisabled();
    assert.dom(GENERAL.button('Get credentials')).hasText('Get credentials', 'Button has default text');
  });

  test('it shows the placeholder and offers the passed options', async function (assert) {
    await render(
      hbs`<GetCredentialsCard @title={{this.title}} @searchLabel={{this.searchLabel}} @placeholder="Search for a role..." @options={{this.options}} />`
    );
    assert
      .dom('[data-test-component="search-select"]#search-input-role')
      .exists('renders search select component by default');
    assert
      .dom(GENERAL.searchSelect.trigger('search-input-role'))
      .hasText('Search for a role...', 'renders placeholder text passed to search select');
    await clickTrigger();

    assert.dom(GENERAL.searchSelect.options).exists({ count: 2 }, 'All roles are offered');
    assert.dom(GENERAL.searchSelect.option(0)).hasText('10-static');
    assert.dom(GENERAL.searchSelect.option(1)).hasText('10');
  });

  for (const [index, role] of ['10-static', '10'].entries()) {
    test(`a role can be selected to retrieve credentials (${role})`, async function (assert) {
      await render(hbs`
        <GetCredentialsCard
          @title={{this.title}}
          @searchLabel={{this.searchLabel}}
          @options={{this.options}}
        />
      `);
      await click(GENERAL.searchSelect.trigger('search-input-role'));
      await click(GENERAL.searchSelect.option(index));

      assert.dom(GENERAL.searchSelect.selectedOption()).hasText(role, 'The chosen role is displayed');
      assert.dom(GENERAL.button('Get credentials')).isEnabled('Credentials can be retrieved');
      await click(GENERAL.button('Get credentials'));

      assert.propEqual(
        this.router.transitionTo.lastCall.args,
        ['vault.cluster.secrets.backend.credentials', role],
        'Navigation passes the role name without requiring a role type'
      );
    });
  }

  test('it allows entering a role name when the roles could not be listed', async function (assert) {
    this.set('options', null);
    await render(hbs`
      <GetCredentialsCard
        @title={{this.title}}
        @searchLabel={{this.searchLabel}}
        @options={{this.options}}
      />
    `);
    await typeIn(GENERAL.inputSearch('search-input-role'), '10-static');

    assert.dom(GENERAL.button('Get credentials')).isEnabled('Manual entry does not require list access');
    await click(GENERAL.button('Get credentials'));
    assert.propEqual(
      this.router.transitionTo.lastCall.args,
      ['vault.cluster.secrets.backend.credentials', '10-static'],
      'The manually entered role can be used to retrieve credentials'
    );
  });

  test('it allows entering a role name in the dropdown when there are no roles', async function (assert) {
    this.set('options', []);
    await render(hbs`
      <GetCredentialsCard
        @title={{this.title}}
        @searchLabel={{this.searchLabel}}
        @options={{this.options}}
      />
    `);
    await click(GENERAL.searchSelect.trigger('search-input-role'));
    await fillIn(GENERAL.searchSelect.searchInput, '10-static');
    await click(GENERAL.searchSelect.option());

    assert.dom(GENERAL.searchSelect.selectedOption()).hasText('10-static', 'The entered role is selected');
    assert.dom(GENERAL.button('Get credentials')).isEnabled('An empty list does not block manual entry');
    await click(GENERAL.button('Get credentials'));
    assert.propEqual(
      this.router.transitionTo.lastCall.args,
      ['vault.cluster.secrets.backend.credentials', '10-static'],
      'The manually entered role can be used without any listed roles'
    );
  });
});
