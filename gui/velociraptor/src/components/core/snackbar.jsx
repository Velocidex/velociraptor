import _ from 'lodash';
import './snackbar.css';

import React from 'react';
import PropTypes from 'prop-types';
import { withRouter } from 'react-router-dom';
import api from '../core/api-service.jsx';
import T from '../i8n/i8n.jsx';

const TIMEOUT = 10 * 1000; // 10 Seconds

let guid = 1;

const getID = ()=>{
    guid++;
    return "ID" + guid;
};

// Handle errors - when the server deletes a flow or hunt or client,
// then we must clear references to them to avoid constantly querying
// for deleted resources.
const hunt_not_found = /Hunt not found/i;

// Native <dialog> opened with showModal(), and react-bootstrap modals
// in their shown state.
const isModalOpen = ()=>{
    return document.querySelector("dialog[open], .modal.show") !== null;
};

class _Snackbar extends React.Component {
    static propTypes = {
        // React router props.
        match: PropTypes.object,
        history: PropTypes.object,
    };

    container_ref = React.createRef();
    live_region_ref = React.createRef();

    componentDidMount = () => {
        api.hooks.push(this.warn);
        this.interval = setInterval(this.tick, 1000);
        this.addURLErrors();
    }

    addURLErrors = ()=>{
        const urlParams = new URLSearchParams(window.location.search);
        let error = urlParams.get('Error');
        if(error) {
            this.warn(error);
            let new_url = new URL(window.location.href);
            new_url.search = '';
            window.history.pushState({}, "", new_url);
        }
    }

    componentWillUnmount = ()=>{
        clearInterval(this.interval);
        this.unmounted = true;
    }

    // Announce toast content to screen readers. Where ariaNotify() is
    // unavailable, fall back to a hidden live region that has been in
    // the page since load.
    announce = (message) => {
        if (!message) {
            return;
        }
        let text = "Error: " + message;
        if (document.body &&
            typeof document.body.ariaNotify === "function") {
            document.body.ariaNotify(text);
            return;
        }
        let region = this.live_region_ref.current;
        if (region) {
            this.announce_count = (this.announce_count || 0) + 1;
            // Toggle a zero-width space so a repeated message is still
            // seen as a new announcement.
            region.textContent = text +
                (this.announce_count % 2 ? "\u200B" : "");
        }
    }

    // Pause dismissal while keyboard focus is inside a toast or a
    // modal dialog is open, and resume the countdown afterwards.
    // Error messages raised while a modal is open are held back until
    // it closes.
    tick = ()=>{
        let is_focused = this.container_ref.current &&
            this.container_ref.current.contains(document.activeElement);
        let paused = is_focused || isModalOpen();
        let now = Date.now();
        if (paused) {
            if (!this.paused_at) {
                this.paused_at = now;
            }
        } else if (this.paused_at) {
            let paused_for = now - this.paused_at;
            _.each(this.state.toasts || [], t=>{
                t.timestamp += paused_for;
            });
            this.paused_at = null;
        }
        if (!paused && this.pending_messages && this.pending_messages.length) {
            let toasts = this.state.toasts || [];
            _.each(this.pending_messages, message=>{
                this.announce(message);
                toasts = this.addMessage(toasts, message);
            });
            this.pending_messages = [];
            this.setState({toasts: toasts, now: now});
            return;
        }
        this.setState({now: now});
    }

    handleFocus = (e)=>{
        // Remember what had focus before the user entered the toast
        // region so focus can be returned there after the last toast
        // is dismissed.
        if (!this.paused_at) {
            this.previous_focus = e.relatedTarget ||
                (e.target !== document.activeElement ?
                 document.activeElement : null);
        }
    }

    addMessage = (toasts, message)=>{
        // If the same message already exists, then just show it
        // again. This prevents lots of toast spam.
        for(let i=0; i<toasts.length; i++) {
            if(message===toasts[i].body) {
                toasts[i].key = getID();
                toasts[i].show = true;
                toasts[i].timestamp = Date.now();
                return toasts;
            }
        }

        toasts.push({
            header: "Error",
            body: message,
            show: true,
            key: getID(),
            timestamp: Date.now(),
        });

        // Only keep the last 5 toasts
        if(toasts.length > 5) {
            toasts = toasts.splice(toasts.length-5);
        }
        return toasts;
    }

    warn = (message) => {
        if(this.unmounted) {
            return;
        }
        this.handle_errors(message);
        if (isModalOpen()) {
            // Do not talk over an open modal; hold the message until
            // the modal closes.
            this.pending_messages = this.pending_messages || [];
            this.pending_messages.push(message);
            return;
        }
        this.announce(message);
        let toasts = this.addMessage(this.state.toasts || [], message);
        this.setState({toasts: toasts});
    };

    handle_errors = message=>{
        if(hunt_not_found.test(message)) {
            console.log(this.props.match);
        }
    };

    state = {
        toasts: [],
        now: Date.now(),
    }

    dismissToast = (t)=>{
        let had_focus = this.container_ref.current &&
            this.container_ref.current.contains(document.activeElement);
        t.show = false;
        this.setState({toasts: this.state.toasts}, ()=>{
            if (!had_focus) {
                return;
            }
            // Move focus to the next remaining toast's Close button,
            // or back to where focus was before the toast region.
            let next = this.container_ref.current &&
                this.container_ref.current.querySelector(".toast .btn-close");
            if (next) {
                next.focus();
            } else if (this.previous_focus &&
                       typeof this.previous_focus.focus === "function" &&
                       document.contains(this.previous_focus)) {
                this.previous_focus.focus();
            }
        });
    }

    render() {
        let now = this.paused_at || this.state.now;

        return <>
                 <div className="toast-container"
                      ref={this.container_ref}
                      role="region"
                      aria-label={T("Notifications")}
                      onFocus={this.handleFocus}>
                   {_.map(this.state.toasts, (t, idx)=>{
                       let timeago = parseInt((t.timestamp + TIMEOUT -
                                               now) / 1000) + 1;
                       if (!t.show || timeago < 0) {
                           return <React.Fragment key={t.key}/>;
                       }
                       return <div className="toast show bg-warning"
                                   key={t.key}>
                                <div className="toast-header">
                                  <strong className="me-auto">{t.header}</strong>
                                  <small>{ timeago }</small>
                                  <button type="button"
                                          className="btn-close"
                                          aria-label={T("Close")}
                                          onClick={()=>this.dismissToast(t)}/>
                                </div>
                                <div className="toast-body">{t.body}</div>
                              </div>;
                   })}
                 </div>
                 <p className="visually-hidden">
                   {T("Screen reader announcements")}
                 </p>
                 <div className="visually-hidden"
                      aria-live="assertive"
                      ref={this.live_region_ref}/>
               </>;
    }
};

export default withRouter(_Snackbar);
