import _ from 'lodash';

import React from 'react';
import PropTypes from 'prop-types';
import Button from 'react-bootstrap/Button';
import ButtonGroup from 'react-bootstrap/ButtonGroup';
import Form from 'react-bootstrap/Form';
import { FontAwesomeIcon } from '@fortawesome/react-fontawesome';
import RegEx from '../forms/regex.jsx';
import T from '../i8n/i8n.jsx';
import UserConfig from '../core/user.jsx';

import './conditions.css';

// Builds the condition of a hunt from the parameters of the New Hunt
// wizard. The hunt request and the estimate both send it.
export function makeHuntCondition(hunt_parameters) {
    let condition = {};
    let include = hunt_parameters.include_condition;

    if (include === "labels") {
        condition.labels = {label: hunt_parameters.include_labels};
    }

    if (include === "os" && hunt_parameters.include_os !== "ALL") {
        condition.os = {os: hunt_parameters.include_os};
    }

    // The client has to match every part that is filled in.
    if (include === "combined") {
        if (!_.isEmpty(hunt_parameters.include_labels)) {
            condition.labels = {label: hunt_parameters.include_labels};
        }

        if (hunt_parameters.include_os !== "ALL") {
            condition.os = {os: hunt_parameters.include_os};
        }

        if (hunt_parameters.include_hostname) {
            condition.hostname_regex = hunt_parameters.include_hostname;
        }

        // A row without a key is one the user has not filled in yet.
        let metadata = _.filter(hunt_parameters.include_metadata, x=>x.key);
        if (!_.isEmpty(metadata)) {
            condition.metadata = metadata;
        }
    }

    if (hunt_parameters.exclude_condition === "labels") {
        condition.excluded_labels = {label: hunt_parameters.excluded_labels};
    }

    return condition;
}

// The reverse of makeHuntCondition. Fills the parameters of the
// wizard from the condition of the hunt that is being copied.
export function setParametersFromCondition(hunt_parameters, condition) {
    condition = condition || {};
    let used = [];

    let labels = condition.labels && condition.labels.label;
    if (!_.isEmpty(labels)) {
        hunt_parameters.include_labels = labels;
        used.push("labels");
    }

    let os = condition.os && condition.os.os;
    if (!_.isEmpty(os)) {
        hunt_parameters.include_os = os;
        used.push("os");
    }

    if (!_.isEmpty(condition.hostname_regex)) {
        hunt_parameters.include_hostname = condition.hostname_regex;
        used.push("combined");
    }

    if (!_.isEmpty(condition.metadata)) {
        hunt_parameters.include_metadata = _.map(condition.metadata, x=>{
            return {key: x.key, regex: x.regex || ""};
        });
        used.push("combined");
    }

    if (used.length === 1) {
        hunt_parameters.include_condition = used[0];
    } else if (used.length > 1) {
        hunt_parameters.include_condition = "combined";
    }

    let excluded = condition.excluded_labels &&
        condition.excluded_labels.label;
    if (!_.isEmpty(excluded)) {
        hunt_parameters.excluded_labels = excluded;
        hunt_parameters.exclude_condition = "labels";
    }
}

// The same check the regex form makes. Go accepts flags such as (?i)
// that JavaScript does not, so they are removed first.
const isValidRegex = value=>{
    try {
        new RegExp((value || "").replace(/\(\?[^)]+\)/, ""));
    } catch(e) {
        return false;
    }
    return true;
};

// The server rejects a condition with an invalid expression. This
// lets the estimate wait while the user is still typing one.
export function isValidCondition(condition) {
    return isValidRegex(condition.hostname_regex) &&
        _.every(condition.metadata, x=>isValidRegex(x.regex));
}

// Edits the list of client metadata conditions. Each row is a
// metadata key and a regex for its value. The server only accepts the
// keys listed in Defaults.indexed_client_metadata, so those are the
// only keys offered.
export class MetadataConditionForm extends React.Component {
    static contextType = UserConfig;

    static propTypes = {
        // An array of {key, regex} objects.
        value: PropTypes.array,
        onChange: PropTypes.func.isRequired,
    };

    indexedKeys = ()=>(this.context && this.context.traits &&
                       this.context.traits.customizations &&
                       this.context.traits.customizations.indexed_client_metadata) || [];

    rows = ()=>this.props.value || [];

    addRow = ()=>{
        let key = this.indexedKeys()[0] || "";
        this.props.onChange([...this.rows(), {key: key, regex: ""}]);
    }

    removeRow = idx=>{
        let rows = [...this.rows()];
        rows.splice(idx, 1);
        this.props.onChange(rows);
    }

    setRow = (idx, field, value)=>{
        let rows = [...this.rows()];
        rows[idx] = Object.assign({}, rows[idx], {[field]: value});
        this.props.onChange(rows);
    }

    render() {
        let indexed = this.indexedKeys();
        if (_.isEmpty(indexed) && _.isEmpty(this.rows())) {
            return <Form.Text className="text-muted">
                     {T("No client metadata keys are indexed. Add keys to Defaults.indexed_client_metadata in the server config to target them.")}
                   </Form.Text>;
        }

        return (
            <div>
              <ButtonGroup>
                <Button variant="default-outline" size="sm"
                        disabled={_.isEmpty(indexed)}
                        onClick={e=>{
                            this.addRow();
                            e.preventDefault();
                            return false;
                        }}>
                  <FontAwesomeIcon icon="plus"/>
                </Button>
              </ButtonGroup>

              {_.map(this.rows(), (x, idx)=>{
                  // A copied hunt can hold a key that is no longer
                  // indexed. Show it so the user can see why the
                  // server rejects the hunt.
                  let keys = _.includes(indexed, x.key) ? indexed :
                      [x.key, ...indexed];

                  return <div key={idx} className="hunt-metadata-condition">
                           <Button variant="default-outline" size="sm"
                                   className="left-joined-btn"
                                   onClick={e=>{
                                       this.removeRow(idx);
                                       e.preventDefault();
                                       return false;
                                   }}>
                             <FontAwesomeIcon icon="trash"/>
                           </Button>
                           <Form.Control
                             as="select"
                             className="hunt-metadata-key"
                             value={x.key}
                             onChange={e=>this.setRow(
                                 idx, "key", e.currentTarget.value)}
                           >
                             {_.map(keys, k=>{
                                 return <option key={k} value={k}>{k}</option>;
                             })}
                           </Form.Control>
                           <RegEx
                             value={x.regex}
                             setValue={v=>this.setRow(idx, "regex", v)}
                           />
                         </div>;
              })}
            </div>
        );
    }
}
