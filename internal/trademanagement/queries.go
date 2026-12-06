package trademanagement

import "time-trading-server/internal/booking/negotiation"

const bookingFacts = `WITH visible_bookings AS (
 SELECT b.id, 'buyer' AS role, b.seller_id AS other_id
 FROM buy_requests r JOIN bookings b ON b.buy_request_id = r.id WHERE r.buyer_id = :viewer
 UNION ALL
 SELECT b.id, 'seller' AS role, r.buyer_id AS other_id
 FROM bookings b JOIN buy_requests r ON r.id = b.buy_request_id WHERE b.seller_id = :viewer
), booking_facts AS (
 SELECT b.id,b.buy_request_id,b.created_at/1000000 AS created_at,b.updated_at/1000000 AS updated_at,b.paid_at/1000000 AS paid_at,b.final_version_no,
        o.version_no,o.title,o.start_at,o.end_at,(o.end_at-o.start_at)/60 AS minutes,o.hourly_rate_cents,o.total_price_cents,
        o.meeting_mode,nullif(o.location,'') AS location,
        v.role, v.other_id,
        CASE b.state WHEN 'paid' THEN
            CASE WHEN :now<o.start_at THEN 'scheduled' WHEN :now<o.end_at THEN 'in_progress' ELSE 'awaiting_release' END
            ELSE b.state END AS status,
        CASE WHEN b.state IN ('negotiating','awaiting_payment') THEN 'negotiating'
             WHEN b.state IN ('paid','disputed') THEN 'booked' ELSE 'ended' END AS grp,
        CASE WHEN b.state='negotiating' AND NOT EXISTS (SELECT 1 FROM booking_contract_acceptances a WHERE a.booking_id=b.id
                    AND a.version_no=o.version_no AND a.role=v.role)
                THEN 'respond'
             WHEN b.state='awaiting_payment' AND v.role='buyer' THEN 'pay'
             WHEN b.state='disputed' AND v.role=(CASE WHEN EXISTS(SELECT 1 FROM booking_dispute_proposals p WHERE p.booking_id=b.id AND p.round_no=2) THEN 'buyer' ELSE 'seller' END)
                THEN 'respond_to_dispute' END AS action,
        (SELECT count(*) FROM conversation_participants me JOIN conversation_participants peer
             ON peer.conversation_id=me.conversation_id AND peer.id<>me.id AND peer.kind='user'
             JOIN conversation_messages m ON m.conversation_id=me.conversation_id AND m.sender_participant_id=peer.id
             WHERE me.conversation_id=(SELECT conversation_id FROM booking_conversations WHERE booking_id=b.id AND room='discussion') AND me.user_id=:viewer AND m.id>coalesce(me.last_read_message_id,0)
             AND m.client_message_id IS NOT NULL) AS unread
 FROM visible_bookings v JOIN bookings b ON b.id=v.id ` + negotiation.LatestOfferJoin + `
) `

const bookingFields = `f.id,f.buy_request_id,f.role,f.other_id,coalesce(person.handle,''),coalesce(person.nickname,''),
 nullif(person.avatar,''),f.grp,f.status,f.action,f.version_no,f.version_no IS f.final_version_no,
 f.title,f.start_at,f.end_at,f.minutes,f.hourly_rate_cents,f.total_price_cents,f.meeting_mode,f.location,f.unread,f.updated_at`

const requestFacts = `WITH activity AS (
 SELECT b.buy_request_id,
    count(*) FILTER (WHERE b.state != 'cancelled') AS used,
    count(*) FILTER (WHERE b.state IN ('negotiating','awaiting_payment')) AS negotiating,
    count(*) FILTER (WHERE b.paid_at IS NOT NULL AND b.state != 'cancelled') AS paid_remaining,
    min(b.created_at)/1000000 AS first_version,min(b.paid_at)/1000000 AS first_paid,max(CASE WHEN b.state = 'cancelled' THEN b.ended_at ELSE b.paid_at END)/1000000 AS last_decision
 FROM bookings b JOIN buy_requests owner ON owner.id=b.buy_request_id WHERE owner.buyer_id=:viewer GROUP BY b.buy_request_id
), requests AS (
 SELECT r.id,r.target_user_id,r.title,r.details,r.attachments,r.duration_minutes,r.hourly_rate_cents,r.expected_total_price_cents,
    r.meeting_mode,nullif(r.location,'') AS location,nullif(r.counterparty_requirements,'') AS requirements,nullif(r.private_notes,'') AS notes,
    p.published_at,p.matching_deadline_at,p.ended_at,p.end_stage,p.end_reason,p.feedback_blocker,p.feedback_suggestion,
    p.revision + (p.matching_deadline_at<=:now AND (p.matching_closed_at IS NULL OR p.matching_closed_at>p.matching_deadline_at)) AS revision,
    max(p.updated_at,CASE WHEN p.matching_deadline_at<=:now AND (p.matching_closed_at IS NULL OR p.matching_closed_at>p.matching_deadline_at) THEN p.matching_deadline_at ELSE p.updated_at END) AS updated_at,
    CASE WHEN p.matching_closed_at<=p.matching_deadline_at THEN p.matching_closed_at
         WHEN p.matching_deadline_at<=:now THEN p.matching_deadline_at END AS closed_at,
    CASE WHEN p.matching_closed_at<=p.matching_deadline_at THEN p.matching_close_reason
         WHEN p.matching_deadline_at<=:now THEN 'deadline' END AS close_reason,
    coalesce(a.used,0) AS used,coalesce(a.paid_remaining,0) AS paid_remaining,coalesce(a.negotiating,0) AS negotiating,a.first_version,a.first_paid,a.last_decision,
    (SELECT min(w.start_at) FROM buy_request_time_windows w WHERE w.buy_request_id=r.id) AS scheduled_at
 FROM buy_requests r JOIN buy_request_publications p ON p.buy_request_id=r.id LEFT JOIN activity a ON a.buy_request_id=r.id
 WHERE r.buyer_id=:viewer
), states AS (
 SELECT requests.*,
    CASE WHEN end_reason='booked' THEN 'booked' WHEN end_reason IN ('no_match','no_deal') THEN 'no_deal'
         WHEN end_reason IS NOT NULL THEN 'cancelled'
         WHEN negotiating>0 THEN 'in_progress'
         WHEN closed_at IS NULL THEN CASE WHEN paid_remaining>0 THEN 'in_progress' ELSE 'matching' END
         WHEN first_paid IS NOT NULL THEN 'booked'
         WHEN close_reason='cancelled' OR (target_user_id IS NOT NULL AND first_version IS NOT NULL) THEN 'cancelled'
         ELSE 'no_deal' END AS status
 FROM requests
), request_facts AS (
 SELECT states.*,CASE WHEN status IN ('matching','in_progress') THEN status ELSE 'ended' END AS grp FROM states
) `

const requestFields = `f.id,f.target_user_id,coalesce(person.handle,''),coalesce(person.nickname,''),nullif(person.avatar,''),
 f.grp,f.status,f.updated_at,f.title,f.duration_minutes,f.hourly_rate_cents,f.expected_total_price_cents,f.meeting_mode,f.location,
 (SELECT json_group_array(json_object('start_at',strftime('%Y-%m-%dT%H:%M:%SZ',w.start_at,'unixepoch'),
    'end_at',strftime('%Y-%m-%dT%H:%M:%SZ',w.end_at,'unixepoch')) ORDER BY w.start_at)
    FROM buy_request_time_windows w WHERE w.buy_request_id=f.id)`

const counterparties = `(SELECT json_group_array(json_object('user_id',seller_id,'handle',handle,'nickname',nickname,'avatar',avatar))
 FROM (SELECT b.seller_id,coalesce(p.handle,'') AS handle,coalesce(p.nickname,'') AS nickname,nullif(p.avatar,'') AS avatar
       FROM bookings b LEFT JOIN profiles p ON p.user_id=b.seller_id WHERE b.buy_request_id=f.id
       AND (f.grp='ended' OR b.state != 'cancelled') GROUP BY b.seller_id ORDER BY min(b.created_at),min(b.id)))`
