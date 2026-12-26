import PropTypes from 'prop-types';
import React from 'react';
import OverlayTrigger from 'react-bootstrap/OverlayTrigger';
import Tooltip from 'react-bootstrap/Tooltip';

import "./tooltip.css";

let tooltip_count = 0;

// Does this node render any text the user can see? Used to tell an
// icon-only button (which needs an accessible name of its own) from a
// control that already has a visible label.
function has_visible_text(node) {
    if (node === null || node === undefined || typeof node === "boolean") {
        return false;
    }
    if (typeof node === "string" || typeof node === "number") {
        return String(node).trim().length > 0;
    }
    if (Array.isArray(node)) {
        return node.some(has_visible_text);
    }
    if (React.isValidElement(node)) {
        return has_visible_text(node.props.children);
    }
    return false;
}

function repeats_label(aria_label, tooltip) {
    return typeof aria_label === "string" &&
        typeof tooltip === "string" &&
        aria_label.trim().toLowerCase() === tooltip.trim().toLowerCase();
}

export default class ToolTip extends React.Component {
    static propTypes = {
        id: PropTypes.string,
        children: PropTypes.node.isRequired,
        tooltip: PropTypes.any,
        placement: PropTypes.string,
    }

    constructor(props) {
        super(props);
        tooltip_count += 1;
        this.generated_id = "velo-tooltip-" + tooltip_count;
        this.state = {show: false};
    }

    handle_toggle = (show) => {
        if (show) {
            document.addEventListener("keydown", this.handle_key_down);
        } else {
            document.removeEventListener("keydown", this.handle_key_down);
        }
        this.setState({show: show});
    }

    // WCAG 1.4.13: allow dismissing the tooltip with Escape without
    // moving the pointer or keyboard focus.
    handle_key_down = (e) => {
        if (e.key === "Escape") {
            this.handle_toggle(false);
        }
    }

    componentWillUnmount() {
        document.removeEventListener("keydown", this.handle_key_down);
    }

    render() {
        if (!this.props.tooltip) {
            return <>{this.props.children}</>;
        }

        let id = this.props.id || this.generated_id;
        let tp = <Tooltip id={id}>
                   {this.props.tooltip}
                 </Tooltip>;

        let children = this.props.children;
        if (React.isValidElement(children)) {
            let extra = {};

            // Wire the tooltip as the description of the trigger. The
            // existing tooltip implementation is kept on purpose; this
            // only makes the existing tooltip available to assistive
            // technology.
            let has_name = children.props["aria-label"] !== undefined ||
                children.props["aria-labelledby"] !== undefined ||
                children.props.title !== undefined ||
                has_visible_text(children.props.children);

            if (typeof this.props.tooltip === "string" &&
                !has_name && this.props.tooltip.trim()) {
                // An icon-only control has no accessible name; use the
                // tooltip text as its name.
                extra["aria-label"] = this.props.tooltip.trim();
            } else if (!children.props["aria-describedby"] &&
                       !children.props["aria-labelledby"] &&
                       !repeats_label(children.props["aria-label"],
                                      this.props.tooltip)) {
                extra["aria-describedby"] = id;
            }

            children = React.cloneElement(children, extra);
        }

        return (
            <OverlayTrigger
              placement={this.props.placement || "top"}
              show={this.state.show}
              onToggle={this.handle_toggle}
              overlay={tp}>
              {children}
            </OverlayTrigger>
        );
    }
}
