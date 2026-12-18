/**
 * Copyright IBM Corp. 2016, 2025
 * SPDX-License-Identifier: BUSL-1.1
 */

/**
 * @module GetCredentialsCard
 * Card-like component that display a title, and SearchSelect component that sends you to a credentials route for the selected item.
 * They are designed to be used in containers that act as flexbox or css grid containers. At this time, only used in the database
 * overview page to select a role and generate credentials
 *
 * @example
 * ```js
 * <GetCredentialsCard
 * @title="Get Credentials"
 * @searchLabel="Role to use"
 * @options={{model.roleOptions}}
 * />
 * ```
 * @param {string} title - The title displays the card title
 * @param {string} searchLabel - The text above the searchSelect component
 * @param {array|null} options - Array of { id, name } roles to choose from. Pass null if the roles could not be listed, which renders a text input to enter the role manually
 * @param {string} [placeholder] - Input placeholder text (default for SearchSelect is 'Search', none for InputSearch)
 */

import Component from '@glimmer/component';
import { service } from '@ember/service';
import { action } from '@ember/object';
import { tracked } from '@glimmer/tracking';

export default class GetCredentialsCard extends Component {
  @service router;
  @tracked role = '';

  // SearchSelect falls back to the text input only when it has no options and new items are disallowed.
  // An empty list still allows entering a role name in the dropdown.
  get cannotListOptions() {
    return this.args.options === null;
  }

  @action
  transitionToCredential(evt) {
    evt.preventDefault();
    const role = this.role;
    if (role) {
      this.router.transitionTo('vault.cluster.secrets.backend.credentials', role);
    }
  }

  @action
  handleInput(value) {
    // if it comes in from the fallback component then the value is a string otherwise it's an array
    if (Array.isArray(value)) {
      this.role = value[0];
    } else {
      this.role = value;
    }
  }
}
